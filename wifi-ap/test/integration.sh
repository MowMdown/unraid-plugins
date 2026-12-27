#!/bin/bash
# End-to-end test of everything except the radio, in network namespaces.
# Needs root, iproute2, iptables, dnsmasq, udhcpc, dig, curl and python3.
set -u
cd "$(dirname "$0")/.." || exit 1
T=$(mktemp -d); FAIL=0; export PYTHONUNBUFFERED=1
NS="t-srv t-tv t-lan t-app t-mac"
PIDS=()
cleanup(){
  kill "${PIDS[@]}" 2>/dev/null
  for n in $NS; do ip netns pids $n 2>/dev/null | xargs -r kill 2>/dev/null; ip netns del $n 2>/dev/null; done
  rm -rf "$T" /etc/netns/t-srv /etc/netns/t-tv
}
trap cleanup EXIT
ok(){ echo "ok    $1"; }
bad(){ echo "FAIL  $1"; FAIL=1; }
yes(){ local n=$1; shift; if "$@" >"$T/out" 2>&1; then ok "$n"; else bad "$n: $(tail -2 "$T/out")"; fi; }
no(){ local n=$1; shift; if "$@" >"$T/out" 2>&1; then bad "$n"; else ok "$n"; fi; }
at(){ local n=t-$1; shift; ip netns exec "$n" "$@"; }
get(){ at tv curl -sS -m 3 -o /dev/null "http://$1/"; }
state(){ python3 -c "import json;print(json.load(open('$T/run/status.json')).get('$1'))" 2>/dev/null; }
waitfor(){ for _ in $(seq 75); do [[ $(state state) == "$1" ]] && return 0; sleep 0.2; done; return 1; }

CGO_ENABLED=0 go build -o "$T/wifi-ap" . || exit 1

for n in $NS; do ip netns add $n; at ${n#t-} ip link set lo up; done
mkdir -p /etc/netns/t-srv /etc/netns/t-tv
echo "nameserver 203.0.113.1" >/etc/netns/t-srv/resolv.conf
: >/etc/netns/t-tv/resolv.conf

# LAN: router with "the internet" behind it, and another device
ip link add br0 netns t-srv type veth peer name eth0 netns t-lan
at srv ip addr add 192.168.1.10/24 dev br0 metric 1; at srv ip link set br0 up
at lan ip addr add 192.168.1.1/24 dev eth0; at lan ip addr add 192.168.1.77/24 dev eth0
at lan ip addr add 203.0.113.1/32 dev lo; at lan ip link set eth0 up
at srv ip route add default via 192.168.1.1 metric 1000
# A device, joined to the access point
ip link add ap0 netns t-srv type veth peer name wifi0 netns t-tv
at srv ip link set ap0 up; at tv ip link set wifi0 up
# A bridge container with a published port, the way Docker does it
ip link add docker0 netns t-srv type veth peer name eth0 netns t-app
at srv ip addr add 172.17.0.1/16 dev docker0; at srv ip link set docker0 up
at app ip addr add 172.17.0.2/16 dev eth0; at app ip link set eth0 up; at app ip route add default via 172.17.0.1
at srv iptables -t nat -A PREROUTING -m addrtype --dst-type LOCAL -p tcp --dport 32400 -j DNAT --to 172.17.0.2:32400
# A container with its own address on br0, and Unraid's host access shim
at srv ip link add mac0 link br0 type macvlan mode bridge; at srv ip link set mac0 netns t-mac
at mac ip link set mac0 name eth0; at mac ip addr add 192.168.1.50/24 dev eth0; at mac ip link set eth0 up
at mac ip route add default via 192.168.1.1

serve(){ at "$1" python3 -m http.server "$2" --bind "${3:-0.0.0.0}" --directory "$T/www" >"$T/$1.log" 2>&1 & PIDS+=($!); }
mkdir "$T/www"; serve srv 80; serve srv 445; serve app 32400; serve mac 80; serve lan 80
at lan dnsmasq -k --conf-file=/dev/null --no-resolv --no-hosts --pid-file= --address=/example.com/203.0.113.1 & PIDS+=($!)

cat >"$T/docker.py" <<'P'
import http.server, json, socketserver, sys
D = {"/networks": [{"Name": "bridge", "Driver": "bridge"}, {"Name": "br0", "Driver": "macvlan"}],
     "/containers/json": [
        {"Names": ["/app"], "NetworkSettings": {"Networks": {"bridge": {"IPAddress": "172.17.0.2"}}}},
        {"Names": ["/pihole"], "NetworkSettings": {"Networks": {"br0": {"IPAddress": "192.168.1.50"}}}}]}
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(json.dumps(D[self.path]).encode())
    def address_string(self): return "docker"
    def log_message(self, *a): pass
socketserver.ThreadingUnixStreamServer(sys.argv[1], H).serve_forever()
P
python3 "$T/docker.py" "$T/docker.sock" & PIDS+=($!)
until [[ -S $T/docker.sock ]]; do sleep 0.1; done
printf '#!/bin/bash\necho x >>%s/rebinds\n' "$T" >"$T/services"; chmod +x "$T/services"; : >"$T/wireless"

cfg(){ printf 'SSID="Tower"\nPASSPHRASE="test-password"\n%s\n' "$1" >"$T/wifi-ap.cfg"; }
start(){ at srv "$T/wifi-ap" -no-radio -config "$T/wifi-ap.cfg" -extra "$T/extra.cfg" -wireless "$T/wireless" -ident "$T/ident" -interval 1s -run "$T/run" \
  -docker "$T/docker.sock" -services "$T/services" daemon >>"$T/daemon.log" 2>&1 & PIDS+=($!); }
stop(){ pkill -TERM -f "^$T/wifi-ap"; for _ in $(seq 40); do pgrep -f "^$T/wifi-ap" >/dev/null || return 0; sleep 0.1; done; return 1; }

cat >"$T/lease" <<'S'
#!/bin/sh
[ "$1" = bound ] || exit 0
ip addr flush dev $interface; ip addr add $ip/$mask dev $interface
ip route replace default via $router; echo "nameserver $dns" >/etc/netns/t-tv/resolv.conf
S
chmod +x "$T/lease"

echo "--- defaults, host access off"
cfg ""; start
yes "daemon reports running" waitfor running
yes "gets an address by DHCP" at tv udhcpc -i wifi0 -n -q -t 5 -T 1 -x hostname:wpad -s "$T/lease"
yes "webGUI on the WiFi address" get 10.77.0.1
yes "webGUI on the server's LAN address" get 192.168.1.10
yes "published container port" get 10.77.0.1:32400
yes "the container sees the client's real address" grep -q '^10\.77\.0\.' "$T/app.log"
yes "a container can control a WiFi device" bash -c "ip netns exec t-tv python3 -m http.server 7000 --directory $T/www >/dev/null 2>&1 & sleep 0.6; ip netns exec t-app curl -sS -m 2 -o /dev/null http://$(at tv ip -4 -br addr show wifi0 | awk '{print $3}' | cut -d/ -f1):7000/; r=\$?; kill %1; exit \$r"
yes "internet works" get 203.0.113.1
yes "internet DNS works" bash -c "ip netns exec t-tv dig +short +time=2 +tries=1 example.com @10.77.0.1 | grep -qx 203.0.113.1"
yes "DNS over TCP works" bash -c "ip netns exec t-tv dig +tcp +short +time=2 +tries=1 example.com @10.77.0.1 | grep -qx 203.0.113.1"
yes "server name resolves to the WiFi address only" test "$(at tv dig +short +time=2 +tries=1 "$(hostname)" @10.77.0.1)" = 10.77.0.1
no  "other LAN devices are blocked" get 192.168.1.77
no  "the router is blocked" get 192.168.1.1
no  "unpublished container ports are blocked" get 172.17.0.2:32400
no  "a device can't claim the name wpad" bash -c "ip netns exec t-tv dig +short +time=1 +tries=1 wpad @10.77.0.1 | grep ."
no  "a faked LAN source address is dropped" bash -c "
  ip netns exec t-tv ip addr add 192.168.1.200/32 dev wifi0
  ip netns exec t-lan timeout 1.5 python3 -c \"import socket; s=socket.socket(2,2); s.bind(('203.0.113.1',9999)); s.recvfrom(9)\" & p=\$!; sleep 0.4
  ip netns exec t-tv python3 -c \"import socket; s=socket.socket(2,2); s.bind(('192.168.1.200',0)); s.sendto(b'x',('203.0.113.1',9999))\"
  ip netns exec t-tv ip addr del 192.168.1.200/32 dev wifi0; wait \$p"
yes "port 53 stays free for Pi-hole" at srv python3 -c "import socket;s=socket.socket();s.bind(('0.0.0.0',53));s.listen();u=socket.socket(2,2);u.bind(('0.0.0.0',53))"
yes "br0 container listed as unreachable" bash -c "grep -q '\"unreachable\":\[\"pihole\"\]' $T/run/status.json"
yes "ap0 added to Unraid's listening interfaces" grep -qx 'include_interfaces="ap0"' "$T/extra.cfg"
yes "services were told to rebind" test -s "$T/rebinds"
no  "killall dnsmasq would not hit ours" bash -c "ip netns pids t-srv | xargs ps -o comm= -p | grep -x dnsmasq"

echo "--- host access on, and a lost firewall hook"
at srv ip link add shim-br0 link br0 type macvlan mode bridge; at srv ip link set shim-br0 up
at srv ip addr add 192.168.1.10/24 dev shim-br0 metric 0
kill -STOP "$(pgrep -f "^$T/wifi-ap")"; at srv iptables -F
no  "LAN stays blocked right after a firewall flush" get 192.168.1.77
yes "internet still works then" get 203.0.113.1
kill -CONT "$(pgrep -f "^$T/wifi-ap")"; sleep 2.2
yes "firewall restored" at srv iptables -C FORWARD -j WIFI_AP
yes "br0 container reachable" get 192.168.1.50
no  "other LAN devices still blocked" get 192.168.1.77
yes "br0 container no longer flagged" bash -c "! grep -q unreachable $T/run/status.json"
yes "client shown in status with its name" bash -c "grep -q '\"name\":\"wpad\",\"ip\":\"10.77.0.' $T/run/status.json"
no  "no device names, addresses or network name in the log" grep -i -E "wpad|$(at tv cat /sys/class/net/wifi0/address)|Tower" "$T/daemon.log"

echo "--- crash recovery, LAN access on, internet and management off"
kill -9 "$(pgrep -f "^$T/wifi-ap")"; sleep 0.3
cfg $'LAN="yes"\nINTERNET="no"\nMANAGEMENT="no"'; rm "$T/run/status.json"; start
yes "starts again after kill -9" waitfor running
yes "LAN device reachable" get 192.168.1.77
no  "internet blocked" get 203.0.113.1
no  "webGUI blocked on the WiFi address" get 10.77.0.1
no  "webGUI blocked on the LAN address" get 192.168.1.10
yes "file shares still reachable" get 10.77.0.1:445
yes "published container port still reachable" get 10.77.0.1:32400

echo "--- radio goes quiet"
REBINDS=$(wc -l <"$T/rebinds"); at tv ip link set wifi0 down; sleep 1.6
yes "outage reported" bash -c "grep -q 'went off the air' $T/run/status.json"
at tv ip link set wifi0 up
yes "recovers by itself" waitfor running
yes "services not told to rebind during the outage" test $(($(wc -l <"$T/rebinds") - REBINDS)) -le 1

echo "--- Unraid's own WiFi gets turned on"
printf '[wlan0]\nWIFI="yes"\n' >"$T/wireless"; sleep 1.6
yes "gives up the card" bash -c "grep -q 'Unraid is using the WiFi card' $T/run/status.json"
: >"$T/wireless"
yes "comes back when it's turned off" waitfor running
printf '[wlan0]\nWIFI="no"\nREGION="DE"\n' >"$T/wireless"; sleep 1.6
yes "picks up a new region" grep -q "region in Unraid's WiFi settings changed" "$T/daemon.log"
yes "and is back right away" waitfor running

echo "--- shutdown"
yes "stops on SIGTERM" stop
yes "reports stopped" test "$(state state)" = stopped
yes "no firewall rules left" bash -c "! ip netns exec t-srv iptables-save | grep -q WIFI_AP"
yes "no processes left" bash -c "! ps -eo stat=,comm= | grep -v ^Z | grep -E 'wifi-ap-(dhcp|radio)'"

echo "--- bad settings"
cfg 'ADDRESS="192.168.1.200/24"'; start
yes "subnet clash reported" bash -c "for i in \$(seq 20); do grep -q 'overlaps' $T/run/status.json && exit 0; sleep 0.1; done; exit 1"
stop

echo "--- the default address is taken"
at srv ip addr add 10.77.5.1/16 dev br0; cfg ""; start
yes "picks another address" bash -c "for i in \$(seq 40); do grep -q '\"address\":\"10.177.77.1\"' $T/run/status.json && exit 0; sleep 0.1; done; exit 1"
yes "a device joins on it" at tv udhcpc -i wifi0 -n -q -t 5 -T 1 -s "$T/lease"
yes "and reaches the container" get 10.177.77.1:32400
stop

[[ $FAIL == 0 ]] && echo PASS || { echo "--- daemon log"; grep -v dnsmasq "$T/daemon.log"; echo FAILED; }
exit $FAIL
