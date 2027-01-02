# WiFi Access Point for Unraid

Turns the server's WiFi card into an always-on network. Devices join it and use the server directly: webGUI, shares, and containers.

## Requirements

- Unraid 7.2.0 or later, x86_64
- A WiFi card whose driver supports access point mode. It can't also be Unraid's own WiFi connection

Check the card from the Unraid terminal:

    iw list | grep -A12 'Supported interface modes'    # needs "* AP"
    iw list | grep -E '^\s+\* [0-9.]+ MHz' | grep -vE 'disabled|no IR|radar'    # usable channels

Intel cards ignore the region. Their firmware keeps 5 GHz closed until it hears a nearby 5 GHz network announce its country, so the plugin scans first. If that doesn't work, it uses 2.4 GHz.

## Install

In **Plugins > Install Plugin**, enter:

    https://raw.githubusercontent.com/mowmdown/unraid-plugins/main/wifi-ap.plg

The network starts straight away, named after the server, with a random password. Both are under Settings > Network Settings > Wireless: Show QR code also shows the password, which is masked otherwise. The Connected Devices tab lists who is on it, and the Wi-Fi icon in the footer shows how many.

The defaults suit most people. Everything beyond the basics is under Advanced View.

The region comes from Unraid: Settings > Network Settings > Wireless > Regulatory region. Most cards other than Intel need one before they allow 5 GHz. Set Wi-Fi there to Access point: Enabled would use the card to join a network instead.

## What joined devices can reach

| | Default |
|---|---|
| Shares: SMB and NFS | yes |
| webGUI, SSH and VM consoles | yes, can be turned off |
| Containers with published ports, or on the host network | yes |
| Containers with their own `br0` address | yes, with "Host access to custom networks" on in Settings > Docker |
| Internet, through the server | yes, can be turned off |
| Each other | yes, can be turned off |
| Other LAN devices, and VMs on `br0` | no, can be turned on |

## Limits

- IPv4 only, one network, no radar (DFS) channels, up to WiFi 5 at 80 MHz.
- It is a separate network, so devices on your normal WiFi can't discover devices on this one (AirPlay, for example).
- The password is stored in plain text in `/boot/config/plugins/wifi-ap/wifi-ap.cfg`.
- Plugins don't load in Unraid's safe mode, so neither does this.

## Security

- WPA3, with WPA2 for older devices. Forged "disconnect" messages are rejected for devices that support protected management frames. WPS is off. If the card can't start with WPA3, the plugin uses WPA2; the status line shows which one is active.
- Joined devices can't open connections to the LAN, fake a LAN address, or claim a name such as `wpad` in DNS. These rules are in place before the network starts, and hold if something flushes the firewall's filter table.
- Everything that knows the password can reach the webGUI's login page, unless you turn that off. Use a strong root password, and turn on SSL/TLS in Settings > Management Access.
- Nothing can prevent radio jamming. Keep a wired way in.

## Getting along with Unraid

- It gives up the card when Unraid's own WiFi connection is turned on.
- Wi-Fi on the Wireless tab is Disabled, Enabled (Unraid joins a network) or Access point.
- Samba and NFS restart when the network is turned on or off, because Unraid has to make them listen on it. A radio outage doesn't cause that.
- Device names and addresses, the network name and the password stay out of the syslog and Unraid's diagnostics.

## How it works

A Go daemon creates `ap0` on the card and supervises Unraid's own `wpa_supplicant` and `dnsmasq`. It adds `ap0` to Unraid's extra listening interfaces, and keeps its firewall rules in chains named `WIFI_AP*`. It never uses `wlan0`, because Unraid would treat that as an uplink and move `br0` containers to it.

Logs go to the syslog, tagged `wifi-ap`.

## Develop

    ../build.sh wifi-ap --local # the package and .plg, not released
    go test ./...
    sudo test/integration.sh    # everything but the radio, in network namespaces

## License

Copyright (C) 2026 MowMdown. Licensed under the GNU General Public License, version 3 only (GPL-3.0-only); see [LICENSE](../LICENSE).
