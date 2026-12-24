package main

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// remotes.json: the remote servers, as the Remote tab saves them.
//
// Both servers run this plugin. The sender logs in as root with its own key; the
// receiver lists the keys it accepts, and each may only run serve (serve.go) as
// that server. So a remote sender can only list, receive, fetch and prune its own
// copies, on the pools picked for it there, and never names a path.

// Server is another server, named by its key.
type Server struct {
	Name string `json:"name"`
	Key  string `json:"key"`
	Host string `json:"host"` // "" for one that only sends here
	Port int    `json:"port"`
}

// SendTo is one this server replicates to. Offers is what it offered last: its
// pools, name => btrfs or zfs.
type SendTo struct {
	Name   string `json:"name"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Offers offers `json:"pools"`
}

// AcceptFrom is one that may send here, to the pools picked.
type AcceptFrom struct {
	Name    string   `json:"name"`
	Key     string   `json:"key"`
	Pools   []string `json:"pools"`
	From    string   `json:"from"` // only from these hosts, "" for any
	Enabled bool     `json:"enabled"`
}

// Remotes is all of it. In the file Send and Accept only name the server.
type Remotes struct {
	Servers []Server     `json:"servers"`
	Send    []SendTo     `json:"send"`
	Accept  []AcceptFrom `json:"accept"`
}

// offers are in the order the server gave them.
type offers []offer

type offer struct{ pool, fs string }

func (o offers) MarshalJSON() ([]byte, error) {
	return inOrder(o, func(one offer) (string, any) { return one.pool, one.fs })
}

func (o *offers) UnmarshalJSON(raw []byte) error {
	*o = offersOf(raw)
	return nil
}

func (o offers) fs(pool string) string {
	for _, one := range o {
		if one.pool == pool {
			return one.fs
		}
	}
	return ""
}

func offersOf(raw json.RawMessage) offers {
	list := offers{}
	for _, m := range members(raw) {
		if fs := text(decode(m.value), ""); fs == "btrfs" || fs == "zfs" {
			list = append(list, offer{m.name, fs})
		}
	}
	return list
}

func (r *Remotes) sendTo(name string) *SendTo {
	for i := range r.Send {
		if r.Send[i].Name == name {
			return &r.Send[i]
		}
	}
	return nil
}

func (r *Remotes) acceptFrom(name string) *AcceptFrom {
	for i := range r.Accept {
		if r.Accept[i].Name == name {
			return &r.Accept[i]
		}
	}
	return nil
}

func (r *Remotes) server(name string) *Server {
	for i := range r.Servers {
		if r.Servers[i].Name == name {
			return &r.Servers[i]
		}
	}
	return nil
}

var remotesFile = unraid.Config("remotes.json")

func loadRemotes() *Remotes {
	raw, _ := os.ReadFile(remotesFile)
	return parseRemotes(raw)
}

func parseRemotes(raw []byte) *Remotes {
	r := &Remotes{Servers: []Server{}, Send: []SendTo{}, Accept: []AcceptFrom{}}
	var saved struct{ Servers, Send, Accept json.RawMessage }
	_ = json.Unmarshal(raw, &saved)
	rows := objects(saved.Servers)
	if saved.Servers == nil {
		// From before the list of servers: the host is in send, the key in accept.
		rows = append(objects(saved.Send), objects(saved.Accept)...)
	}
	for _, o := range rows {
		name := text(o["name"], "")
		if name == "" {
			continue
		}
		s := r.server(name)
		if s == nil {
			r.Servers = append(r.Servers, Server{Name: name, Port: 22})
			s = &r.Servers[len(r.Servers)-1]
		}
		if key := text(o["key"], ""); key != "" {
			s.Key = key
		}
		if host := text(o["host"], ""); host != "" {
			s.Host, s.Port = host, portOf(o["port"])
		}
	}
	for _, m := range members(saved.Send) {
		var row struct{ Name, Pools json.RawMessage }
		_ = json.Unmarshal(m.value, &row)
		if s := r.server(text(decode(row.Name), "")); s != nil && s.Host != "" {
			r.Send = append(r.Send, SendTo{s.Name, s.Host, s.Port, offersOf(row.Pools)})
		}
	}
	for _, o := range objects(saved.Accept) {
		s := r.server(text(o["name"], ""))
		if s == nil {
			continue
		}
		pools := o["pools"]
		if pools == nil && o["pool"] != nil { // one pool, as the first version had it
			pools = []any{o["pool"]}
		}
		r.Accept = append(r.Accept, AcceptFrom{s.Name, s.Key, textsOf(pools), text(o["from"], ""), truthy(o["enabled"])})
	}
	return r
}

func portOf(v any) int {
	if n, _ := strconv.Atoi(strings.TrimSpace(text(v, ""))); n != 0 {
		return n
	}
	return 22
}

// textsOf lists the texts in a JSON list, each once.
func textsOf(v any) []string {
	texts := []string{}
	values, _ := v.([]any)
	if keyed, ok := v.(object); ok { // a PHP list with gaps
		for _, one := range keyed {
			values = append(values, one)
		}
		slices.SortFunc(values, func(a, b any) int { return strings.Compare(text(a, ""), text(b, "")) })
	}
	for _, one := range values {
		if s := text(one, ""); s != "" && !slices.Contains(texts, s) {
			texts = append(texts, s)
		}
	}
	return texts
}

// changeRemotes runs change under a lock: saving the lists, and keeping what a
// server offers, both write the file again.
func changeRemotes(change func(r *Remotes) error) error {
	lock, err := lockFile("remotes", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	return change(loadRemotes())
}

func (r *Remotes) write() error {
	send, accept := []object{}, []object{}
	for _, s := range r.Send {
		send = append(send, object{"name": s.Name, "pools": s.Offers})
	}
	for _, a := range r.Accept {
		accept = append(accept, object{"name": a.Name, "pools": a.Pools, "from": a.From, "enabled": a.Enabled})
	}
	if err := writeJSON(remotesFile, object{"servers": r.Servers, "send": send, "accept": accept}); err != nil {
		return fmt.Errorf("Cannot save the remote servers: %w", err)
	}
	return nil
}

// learn keeps the pools a server offers, for the Replicate targets.
func learn(name string, offered offers) {
	_ = changeRemotes(func(r *Remotes) error {
		s := r.sendTo(name)
		if s == nil || slices.Equal(s.Offers, offered) {
			return nil
		}
		s.Offers = offered
		return r.write()
	})
}

// targets lists the pools of a kind on remote servers, as Replicate has them:
// remote:<server>:<pool> => how it shows.
func (r *Remotes) targets(fs string) targetList {
	list := targetList{}
	for _, s := range r.Send {
		for _, o := range s.Offers {
			if o.fs == fs {
				list = append(list, [2]string{"remote:" + s.Name + ":" + o.pool, s.Name + ":" + unraid.DriveName(o.pool)})
			}
		}
	}
	return list
}

type targetList [][2]string

func (t targetList) MarshalJSON() ([]byte, error) {
	return inOrder(t, func(one [2]string) (string, any) { return one[0], one[1] })
}

// ---- Saving what the Remote tab sends ----

var (
	serverNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	hostRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`)
	// from= in authorized_keys: hosts, IPs, CIDRs, * and ?, ! to exclude; comma
	// separated.
	fromRe = regexp.MustCompile(`^(!?[A-Za-z0-9.:*?/-]+(,!?[A-Za-z0-9.:*?/-]+)*)?$`)
)

// saveRemotes checks and saves the lists, then rewrites authorized_keys: servers
// [{key, host, port}], send [row of servers] and accept [{server (its row), pools,
// from, enabled}].
func saveRemotes(servers, send, accept json.RawMessage) error {
	return changeRemotes(func(old *Remotes) error {
		r := &Remotes{}
		pools := mountedPools()
		mine, err := ownKey()
		if err == nil {
			err = r.setServers(objects(servers), old, parseKey(mine))
		}
		if err == nil {
			err = r.setSend(members(send), old)
		}
		if err == nil {
			err = r.setAccept(objects(accept), old, pools)
		}
		if err == nil {
			err = r.write()
		}
		if err != nil {
			return err
		}
		// A server taken away, or now at another address: its host key goes.
		for _, was := range old.Servers {
			if now := r.server(was.Name); was.Host != "" && (now == nil || now.Host != was.Host || now.Port != was.Port) {
				forgetHost(was)
			}
		}
		// No longer sent to: its holds on the last autosnaps sent go too.
		for _, was := range old.Send {
			for _, p := range pools {
				if r.sendTo(was.Name) == nil && p.FS == "zfs" {
					releaseSent(p.Root, was.Name)
				}
			}
		}
		if err := syncAuthorizedKeys(r.Accept); err != nil {
			return fmt.Errorf("Saved, but cannot update %s: %w", unraid.AuthorizedKeys(), err)
		}
		return nil
	})
}

// setServers: each is named by the comment of its key; one saved before without a
// comment keeps its name.
func (r *Remotes) setServers(rows []object, old *Remotes, mine string) error {
	named, taken := map[string]string{}, map[string]string{} // by key
	for _, s := range old.Servers {
		if key := parseKey(s.Key); key != "" {
			named[key] = s.Name
		}
	}
	r.Servers = []Server{}
	for i, o := range rows {
		row, pasted := fmt.Sprintf("Server %d", i+1), text(o["key"], "")
		key, name := parseKey(pasted), keyName(pasted)
		if name == "" {
			name = named[key]
		}
		s := Server{Name: name, Key: key, Host: strings.TrimSpace(text(o["host"], "")), Port: portOf(o["port"])}
		switch {
		case key == "":
			return fmt.Errorf("%s: the key is not an SSH public key (paste the whole line from the other server's Remote tab, ssh-ed25519 AAAA... snapshot-browser@name)", row)
		case key == mine:
			return fmt.Errorf("%s: that is this server's own key. Paste the key shown on the other server's Remote tab", row)
		case taken[key] != "":
			return fmt.Errorf("%s: the same key as %s", row, taken[key])
		case name == "":
			return fmt.Errorf("%s: the key has no name at its end (snapshot-browser@name): paste the whole line", row)
		case !serverNameRe.MatchString(name):
			return fmt.Errorf("%s: cannot name a server %s (letters, digits, - and _)", row, name)
		case r.server(name) != nil:
			return fmt.Errorf("Two servers are named %s: each server's key must end in its own name", name)
		case s.Host != "" && !hostRe.MatchString(s.Host):
			return fmt.Errorf("Bad host for %s: %s", name, s.Host)
		case s.Port < 1 || s.Port > 65535:
			return fmt.Errorf("Bad SSH port for %s", name)
		}
		taken[key] = name
		r.Servers = append(r.Servers, s)
	}
	return nil
}

// row is the server in a row of the list: its name comes from the key, which may
// just have changed.
func (r *Remotes) row(v any) *Server {
	i, err := strconv.Atoi(text(v, ""))
	if err != nil || i < 0 || i >= len(r.Servers) {
		return nil
	}
	return &r.Servers[i]
}

func (r *Remotes) setSend(rows []member, old *Remotes) error {
	r.Send = []SendTo{}
	for _, m := range rows {
		s := r.row(decode(m.value))
		if s == nil || r.sendTo(s.Name) != nil {
			continue
		}
		if s.Host == "" {
			return fmt.Errorf("Give %s a host to send to it", s.Name)
		}
		// What it offers stays known until the next login says otherwise.
		to := SendTo{s.Name, s.Host, s.Port, offers{}}
		if was := old.sendTo(s.Name); was != nil {
			to.Offers = was.Offers
		}
		r.Send = append(r.Send, to)
	}
	return nil
}

func (r *Remotes) setAccept(rows []object, old *Remotes, pools []Pool) error {
	r.Accept = []AcceptFrom{}
	seen := map[string]bool{}
	for _, o := range rows {
		s := r.row(o["server"])
		if s == nil || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		a := AcceptFrom{s.Name, s.Key, textsOf(o["pools"]), strings.Join(strings.Fields(text(o["from"], "")), ""), truthy(o["enabled"])}
		if len(a.Pools) == 0 {
			if !a.Enabled {
				continue
			}
			return fmt.Errorf("Pick at least one pool or disk for %s to receive on", s.Name)
		}
		for _, id := range a.Pools {
			// Not mounted right now is fine for one saved before (an unplugged drive).
			was := old.acceptFrom(s.Name)
			if _, ok := findPool(pools, id); !ok && (was == nil || !slices.Contains(was.Pools, id)) {
				return fmt.Errorf("%s is not a btrfs or zfs pool or disk here", id)
			}
		}
		if !fromRe.MatchString(a.From) {
			return fmt.Errorf("Bad host list for %s: %s (hosts or IPs, comma separated; * and CIDR allowed)", s.Name, a.From)
		}
		r.Accept = append(r.Accept, a)
	}
	return nil
}

var errNoServer = errors.New("No such remote server")

// SSH between the servers: the keys, who may log in here, and requests.

const (
	// protocol is what serve speaks; both servers must have the same.
	protocol     = 4
	otherVersion = "runs a different version of the plugin; update both"
)

var (
	sshKey     = unraid.Config("ssh/id_ed25519")
	knownHosts = unraid.Config("ssh/known_hosts")
	// One login per server is shared by all requests to it and closes after 10
	// minutes without any, so the other end's log isn't full of logins. The socket
	// is our own: a shell opened by hand must never go over this connection, which
	// can only run serve. closeLogins closes them all.
	sharedLogin = "ControlPath=" + unraid.Run("ssh-%C")
)

// ---- Keys ----

// ownKey is this server's public key for logging in to the others, made on first
// use.
func ownKey() (string, error) {
	if _, err := os.Stat(sshKey); err != nil {
		if err := os.MkdirAll(filepath.Dir(sshKey), 0o700); err != nil {
			return "", err
		}
		host, _ := os.Hostname()
		if _, err := run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "snapshot-browser@"+host, "-f", sshKey); err != nil {
			return "", fmt.Errorf("ssh-keygen: %w", err)
		}
	}
	raw, err := os.ReadFile(sshKey + ".pub")
	return strings.TrimSpace(string(raw)), err
}

var (
	keyTypes = []string{"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		"sk-ssh-ed25519@openssh.com"}
	keyRe    = regexp.MustCompile(`^[A-Za-z0-9+/]{60,}={0,3}$`)
	notName  = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	fieldsRe = regexp.MustCompile(`\s+`)
)

// parseKey checks a pasted public key and returns its type and the key alone: the
// comment and any options are dropped, so nothing sneaks into authorized_keys.
// "" when it is no key.
func parseKey(pasted string) string {
	f := strings.Fields(pasted)
	if len(f) < 2 || !slices.Contains(keyTypes, f[0]) || !keyRe.MatchString(f[1]) {
		return ""
	}
	return f[0] + " " + f[1]
}

// keyName is the name a pasted key goes by: of its comment, as ownKey makes it,
// the part after the last @, up to the first dot.
func keyName(pasted string) string {
	f := fieldsRe.Split(strings.TrimSpace(pasted), 3)
	if len(f) < 3 {
		return ""
	}
	name := f[2][strings.LastIndex(f[2], "@")+1:]
	name, _, _ = strings.Cut(name, ".")
	name = strings.TrimLeft(notName.ReplaceAllString(name, "-"), "-_")
	return name[:min(len(name), 32)]
}

// These lines find our block again, so their wording never changes.
const (
	authBegin = "# BEGIN snapshot-browser paired servers (managed by the plugin: Snapshot Browser > Remote)"
	authEnd   = "# END snapshot-browser paired servers"
)

// syncAuthorizedKeys rewrites our block in root's authorized_keys to hold exactly
// the enabled servers; lines outside it are kept.
func syncAuthorizedKeys(accept []AcceptFrom) error {
	file := unraid.AuthorizedKeys()
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	now := withKeys(string(old), accept)
	if now == string(old) {
		return nil
	}
	// Through a link to where the file really is (the flash drive), so the link
	// stays and the keys outlive a reboot.
	if to, err := filepath.EvalSymlinks(file); err == nil {
		file = to
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".sb.tmp"
	if err := os.WriteFile(tmp, []byte(now), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func withKeys(old string, accept []AcceptFrom) string {
	keys, ours := []string{}, false
	for _, l := range lines(old) {
		switch {
		case l == authBegin:
			ours = true
		case l == authEnd:
			ours = false
		case !ours:
			keys = append(keys, l)
		}
	}
	block := []string{}
	for _, a := range accept {
		if l := a.authLine(); l != "" {
			block = append(block, l)
		}
	}
	if len(block) > 0 {
		keys = append(append(append(keys, authBegin), block...), authEnd)
	}
	if len(keys) == 0 {
		return ""
	}
	return strings.Join(keys, "\n") + "\n"
}

// authLine lets its key run serve as that server and nothing else: no shell,
// terminal or forwarding. "" when it is off or anything in it is not in order.
func (a AcceptFrom) authLine() string {
	key := parseKey(a.Key)
	if !a.Enabled || key == "" || !serverNameRe.MatchString(a.Name) {
		return ""
	}
	only := ""
	if a.From != "" {
		if !fromRe.MatchString(a.From) {
			return "" // never without the limit that was asked for
		}
		only = `,from="` + a.From + `"`
	}
	return fmt.Sprintf(`command="%s serve %s",restrict%s %s snapshot-browser:%s`, unraid.Engine(), a.Name, only, key, a.Name)
}

// ---- Requests ----

// ssh is the command line that has a server do a request, waiting so many seconds
// for it to answer the login. Each argument is URL-encoded, as serve splits them on
// spaces.
func (s *SendTo) ssh(wait int, request ...string) []string {
	argv := []string{"ssh", "-T", "-i", sshKey, "-p", strconv.Itoa(s.Port)}
	for _, option := range []string{"BatchMode=yes", "IdentitiesOnly=yes", "LogLevel=ERROR", "StrictHostKeyChecking=accept-new",
		"UserKnownHostsFile=" + knownHosts, "ConnectTimeout=" + strconv.Itoa(wait), "ServerAliveInterval=30", "ServerAliveCountMax=4",
		"ControlMaster=auto", "ControlPersist=10m", sharedLogin} {
		argv = append(argv, "-o", option)
	}
	words := []string{}
	for _, a := range request {
		words = append(words, url.PathEscape(a))
	}
	return append(argv, "root@"+s.Host, strings.Join(words, " "))
}

const loginWait = 15 // seconds

// ask has a server do a request that answers in JSON.
func (s *SendTo) ask(answer any, request ...string) error {
	return s.askWithin(loginWait, answer, request...)
}

func (s *SendTo) askWithin(wait int, answer any, request ...string) error {
	if _, err := ownKey(); err != nil {
		return err
	}
	cmd := long(s.ssh(wait, request...)...)
	// The shared login goes on in the background and may keep stderr open.
	cmd.WaitDelay = time.Second
	out, err := output(cmd)
	if err != nil {
		return s.explain(err)
	}
	if err := json.Unmarshal([]byte(out), answer); err != nil {
		return fmt.Errorf("%s gave no answer: %w", s.Name, err)
	}
	return nil
}

var (
	otherHostRe = regexp.MustCompile(`REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed`)
	refusedRe   = regexp.MustCompile(`Permission denied|publickey`)
	prefixRe    = regexp.MustCompile(`(?m)^snapshot-browser: `)
)

// explain gives the reason the other end gave, or says what to do about a login
// that is refused.
func (s *SendTo) explain(err error) error {
	why := strings.TrimSpace(prefixRe.ReplaceAllString(err.Error(), ""))
	const servers = "Remote > Remote Servers"
	switch {
	case otherHostRe.MatchString(why):
		return fmt.Errorf("%s answers with a different SSH host key than when this server first logged in. If it was reinstalled, remove it under %s, Apply, then add it again", s.Host, servers)
	case refusedRe.MatchString(why):
		return fmt.Errorf("%s does not accept this server's key yet: add it under %s on %s and tick it under Accept from there (%s)", s.Host, servers, s.Host, why)
	case strings.HasPrefix(why, "ssh "): // nothing but the command and its exit code
		return errors.New("the connection was lost")
	}
	return errors.New(why)
}

// serverInfo is what a server says of itself: the pools it offers this one.
type serverInfo struct {
	Protocol int             `json:"protocol"`
	You      string          `json:"you"`
	Host     string          `json:"host"`
	Pools    json.RawMessage `json:"pools"` // name => {fs, free}
}

// info asks for it. The pools become the Replicate targets there.
func (s *SendTo) info(wait int) (*serverInfo, error) {
	var info serverInfo
	if err := s.askWithin(wait, &info, "info"); err != nil {
		return nil, err
	}
	if info.Protocol != protocol {
		return nil, fmt.Errorf("%s %s", s.Name, otherVersion)
	}
	s.Offers = offers{}
	for _, m := range members(info.Pools) {
		o, _ := decode(m.value).(object)
		if fs := text(o["fs"], ""); fs == "btrfs" || fs == "zfs" {
			s.Offers = append(s.Offers, offer{m.name, fs})
		}
	}
	learn(s.Name, s.Offers)
	return &info, nil
}

// free is the space on a pool it offers, 0 when not known.
func (i *serverInfo) free(pool string) int64 {
	for _, m := range members(i.Pools) {
		if o, _ := decode(m.value).(object); m.name == pool {
			n, _ := strconv.ParseFloat(text(o["free"], ""), 64)
			return int64(n)
		}
	}
	return 0
}

// forgetHost takes a server's host key out of known_hosts, so the next login takes
// the key it answers with (a new address, or a reinstall), and closes the login
// still open there.
func forgetHost(s Server) {
	_, _ = run("ssh", "-O", "exit", "-o", sharedLogin, "-p", strconv.Itoa(s.Port), "root@"+s.Host)
	host := s.Host
	if s.Port != 22 {
		host = fmt.Sprintf("[%s]:%d", s.Host, s.Port)
	}
	if _, err := os.Stat(knownHosts); err == nil {
		_, _ = run("ssh-keygen", "-R", host, "-f", knownHosts)
		_ = os.Remove(knownHosts + ".old")
	}
}

// closeLogins closes the logins still open, once nothing uses them.
func closeLogins() {
	sockets, _ := filepath.Glob(unraid.Run("ssh-*"))
	for _, socket := range sockets {
		_, _ = run("ssh", "-O", "exit", "-o", "ControlPath="+socket, "any")
		_ = os.Remove(socket)
	}
}

// ---- Sending ----

// there is a pool on a remote server as the target of a replication. The server
// keeps a copy only once it has confirmed the size and sha256 of what left here.
//
// zfs holds the last autosnap sent, with a tag for that pool, until the next one
// is, so it is still here to build on however long the server is off. An encrypted
// dataset is sent raw: it is never decrypted here, nor there.
type there struct {
	*SendTo
	pool string

	lock  *os.File
	space int64
	aside bool // zfs: the next one is a full copy, to take the place of the one there
}

func (t *there) name() string { return t.Name + "/" + t.pool }

var remoteSent = unraid.Run("remote-sent")

func (t *there) open(r *replication) ([]known, error) {
	// One at a time per source and target (a scheduled run and one started by
	// hand): the other end drops a copy left uncommitted when the next send of it
	// starts, which must not be one still going.
	id := md5.Sum([]byte(r.source() + ">" + t.name()))
	lock, err := lockFile("remote-"+hex.EncodeToString(id[:8]), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("a replication of %s to %s is already running", r.source(), t.name())
	}
	t.lock = lock
	info, err := t.info(loginWait)
	if err != nil {
		return nil, err
	}
	switch kind := t.Offers.fs(t.pool); kind {
	case r.from.FS:
	case "":
		return nil, fmt.Errorf("%s does not offer %s to this server (or it is not mounted there)", t.Name, unraid.Mountpoint(t.pool))
	default:
		return nil, fmt.Errorf("%s on %s is %s, not %s", unraid.Mountpoint(t.pool), t.Name, kind, r.from.FS)
	}
	t.space = info.free(t.pool)
	if r.from.FS == "zfs" {
		if encrypted, _ := zfsGet(r.place(), "encryption"); encrypted != "off" && encrypted != "-" && encrypted != "" {
			r.raw = []string{"-w"}
		}
	}
	return t.copiesOn(t.pool, r.rel)
}

func (t *there) close() {
	if t.lock != nil {
		_ = t.lock.Close()
	}
}

func (t *there) free() int64 { return t.space }

// newestGone: the server keeps the old copy beside the full one, renamed.
func (t *there) newestGone(r *replication, newest string) error {
	r.say("The newest snapshot on %s, %s, is gone here, so changes can't be added to that copy: sending a full one", t.name(), newest)
	t.aside = true
	return nil
}

// copiesOn asks for the copies of rel there, oldest first. A copy goes by the id of
// the snapshot here it was sent from.
func (s *SendTo) copiesOn(pool, rel string) ([]known, error) {
	var answer struct {
		IDs json.RawMessage `json:"ids"`
	}
	if err := s.ask(&answer, "list", pool, rel); err != nil {
		return nil, err
	}
	if answer.IDs == nil {
		return nil, fmt.Errorf("%s %s", s.Name, otherVersion)
	}
	return knownIn(answer.IDs), nil
}

// knownIn reads name => id.
func knownIn(ids json.RawMessage) []known {
	list := []known{}
	for _, m := range members(ids) {
		list = append(list, known{m.name, []string{text(decode(m.value), "")}})
	}
	return list
}

func (t *there) receive(r *replication, send []string, snap string) error {
	request := []string{"recv", t.pool, r.rel, snap, r.from.FS, "-", r.source()}
	if r.there != "" {
		request[5] = r.there
	}
	if t.aside {
		request = append(request, "aside")
	}
	got, err := t.stream(send, request)
	if err != nil {
		return fmt.Errorf("send of %s: %w", snap, err)
	}
	// The pages ask that server again (askCopies), also when the answer to the commit
	// is lost.
	touch(remoteSent)
	var done struct {
		Aside string `json:"aside"`
	}
	if err := t.ask(&done, "commit", t.pool, r.rel, snap, strconv.FormatInt(got.Size, 10), got.SHA256); err != nil {
		return fmt.Errorf("send of %s: %w", snap, err)
	}
	touch(remoteSent)
	r.say("  received %s on %s (%s)", snap, t.name(), size(got.Size))
	if done.Aside != "" {
		r.say("  the old copy is kept on %s as %s", t.Name, done.Aside)
	}
	t.aside = false
	if r.from.FS == "zfs" && strings.HasPrefix(snap, "autosnap_") {
		if err := holdOnly(r.place(), snap, "snapshot-browser:"+t.name()); err != nil {
			r.say("Could not hold %s: %v", snap, err)
		}
	}
	return nil
}

// arrived is what the other end says it got.
type arrived struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// stream sends the output of a command as the input of a request, and checks that
// all of it arrived.
func (t *there) stream(send, request []string) (got arrived, err error) {
	sender, server := long(send...), long(t.ssh(loginWait, request...)...)
	out, err := sender.StdoutPipe()
	if err != nil {
		return got, err
	}
	in, err := server.StdinPipe()
	if err != nil {
		return got, err
	}
	var answer bytes.Buffer
	server.Stdout = &answer
	served, err := begin(server)
	if err != nil {
		return got, err
	}
	sent, err := begin(sender)
	if err != nil {
		_ = in.Close()
		_ = served()
		return got, err
	}
	sum := sha256.New()
	n, broken := io.CopyBuffer(io.MultiWriter(in, sum), out, make([]byte, 1<<20))
	_ = out.Close() // ends the send when the server broke off
	sendErr := sent()
	_ = in.Close()
	if err := served(); err != nil && (broken != nil || sendErr == nil) {
		return got, fmt.Errorf("%s could not receive it: %w", t.Name, t.explain(err))
	}
	if sendErr != nil {
		return got, sendErr
	}
	if json.Unmarshal(answer.Bytes(), &got) != nil || got.Size != n || got.SHA256 != hex.EncodeToString(sum.Sum(nil)) {
		return got, errors.New("it did not arrive whole")
	}
	return got, nil
}

func touch(file string) {
	now := time.Now()
	if os.Chtimes(file, now, now) != nil {
		_ = os.WriteFile(file, nil, 0o644)
	}
}

// ---- Bases ----

// Replication bases on remote servers. The base for the next send is the newest
// copy there that is here too, found by comparing what is on them, never by name
// and never from a record kept here.

// pair is a snapshot both ends have, by its name on each.
type pair struct{ here, there string }

// sharedWith lists the snapshots here that a server has too, in the order they
// arrived there, so the last one is the base. The order here can differ: one
// fetched back from there is dated when it came back. A btrfs one received here can
// be known there by the uuid it had at its source as well: a send of it carries
// that on.
func sharedWith(snaps Snaps, theirs []known) []pair {
	named := map[string]string{} // id => name here
	for _, s := range snaps {
		for _, id := range s.IDs {
			named[id] = s.Name
		}
	}
	both := []pair{}
	for _, k := range theirs {
		if here, ok := named[k.ids[0]]; ok {
			both = slices.DeleteFunc(both, func(p pair) bool { return p.here == here })
			both = append(both, pair{here, k.name})
		}
	}
	return both
}

// copiesThere is what the servers sent to have of this one's snapshots.
type copiesThere struct {
	Asked   int64    `json:"asked"`
	Send    []SendTo `json:"send"` // the servers asked
	Copies  []copied `json:"copies"`
	Unknown []silent `json:"unknown"`
	at      time.Time
}

// copied: the copies of <pool>/<rel> on <server>/<its pool>, snapshot => id.
type copied struct {
	Of  string          `json:"of"`
	On  string          `json:"on"`
	IDs json.RawMessage `json:"ids"`
}

// silent is a server that did not answer, or not for every pool.
type silent struct {
	Name  string   `json:"name"`
	Why   string   `json:"why"`
	Kinds []string `json:"kinds"` // of its pools
}

// inventory is a server's answer to that.
type inventory struct {
	Protocol int             `json:"protocol"`
	Pools    json.RawMessage `json:"pools"` // name => inventoryPool
	Missing  []string        `json:"missing"`
}

type inventoryPool struct {
	FS     string          `json:"fs"`
	Copies json.RawMessage `json:"copies"` // rel => inventoryCopy
}

type inventoryCopy struct {
	From string          `json:"from"`
	IDs  json.RawMessage `json:"ids"`
}

// each goes through all the copies on a server.
func (i *inventory) each(do func(pool, fs, rel string, c inventoryCopy)) {
	for _, m := range members(i.Pools) {
		var p inventoryPool
		_ = json.Unmarshal(m.value, &p)
		for _, one := range members(p.Copies) {
			var c inventoryCopy
			if json.Unmarshal(one.value, &c) == nil && c.From != "" {
				do(m.name, p.FS, one.name, c)
			}
		}
	}
}

var (
	remoteCopiesFile = unraid.Run("remote-copies.json")
	lastAsked        *copiesThere // by this run
)

// askCopies asks each server sent to. An answer is reused for a minute; askAgain
// drops it. A whole answer is also saved, for the pages. why (refresh or prune) is
// for the syslog there.
func askCopies(why string) *copiesThere {
	if lastAsked != nil && time.Since(lastAsked.at) < time.Minute {
		return lastAsked
	}
	got := &copiesThere{Asked: time.Now().Unix(), Send: loadRemotes().Send, Copies: []copied{}, Unknown: []silent{}}
	for _, s := range got.Send {
		// Never offered a pool (not tested yet): nothing was sent there.
		if len(s.Offers) == 0 {
			continue
		}
		var there inventory
		err := s.askWithin(5, &there, "inventory", why)
		quiet := silent{Name: s.Name}
		switch {
		case err != nil:
			quiet.Why = err.Error()
		case there.Protocol != protocol:
			quiet.Why = "it " + otherVersion
		case len(there.Missing) > 0:
			quiet.Why, quiet.Kinds = strings.Join(there.Missing, ", ")+" is not mounted there", []string{"btrfs", "zfs"}
		}
		if quiet.Why != "" {
			if quiet.Kinds == nil {
				for _, o := range s.Offers {
					quiet.Kinds = append(quiet.Kinds, o.fs)
				}
			}
			got.Unknown = append(got.Unknown, quiet)
		}
		if err == nil && there.Protocol == protocol {
			there.each(func(pool, _, _ string, c inventoryCopy) {
				got.Copies = append(got.Copies, copied{c.From, s.Name + "/" + pool, c.IDs})
			})
		}
	}
	got.at = time.Now()
	if len(got.Unknown) == 0 {
		_ = writeJSON(remoteCopiesFile, got)
	}
	lastAsked = got
	return got
}

func askAgain() { lastAsked = nil }

// savedCopies is the last whole answer, however old, so that opening a page logs in
// nowhere. nil when there is none that still holds: a copy was sent since it was
// asked for, or the servers sent to have changed.
func savedCopies() *copiesThere {
	raw, err := os.ReadFile(remoteCopiesFile)
	var got copiesThere
	if err != nil || json.Unmarshal(raw, &got) != nil || !reflect.DeepEqual(got.Send, loadRemotes().Send) {
		return nil
	}
	if st, err := os.Stat(remoteSent); err == nil && got.Asked <= st.ModTime().Unix() {
		return nil
	}
	return &got
}

// markBases marks the replication bases on remote servers among the items of a
// pool: in Remote, and in Base as those of pools here are.
func (c *copiesThere) markBases(items Items, p Pool) {
	for _, one := range c.Copies {
		rel, ok := strings.CutPrefix(one.Of, p.ID+"/")
		it := items.get(rel)
		if !ok || it == nil {
			continue
		}
		both := sharedWith(it.Snaps, knownIn(one.IDs))
		if len(both) == 0 {
			continue
		}
		for i := range it.Snaps {
			if s := &it.Snaps[i]; s.Name == both[len(both)-1].here {
				s.Base, s.remote = append(s.Base, one.On), append(s.remote, one.On)
			}
		}
	}
}

// has says whether anything of a pool was sent anywhere.
func (c *copiesThere) has(p Pool) bool {
	return slices.ContainsFunc(c.Copies, func(one copied) bool { return strings.HasPrefix(one.Of, p.ID+"/") })
}

type basesAnswer struct {
	// Pool => rel => snapshot => the pools on servers that build on it.
	Bases   map[string]map[string]map[string][]string `json:"bases"`
	Unknown map[string]string                         `json:"unknown"` // server => why it could not be asked
}

// allBases is what the pages show of them, fetched after their tables, so a server
// that is off never holds those up: by the last answer, or asked now with refresh or
// when there is none.
func allBases(refresh bool) basesAnswer {
	a := basesAnswer{map[string]map[string]map[string][]string{}, map[string]string{}}
	var got *copiesThere
	if !refresh {
		got = savedCopies()
	}
	if got == nil {
		got = askCopies("refresh")
	}
	for _, p := range mountedPools() {
		for _, s := range got.Unknown {
			if slices.Contains(s.Kinds, p.FS) {
				a.Unknown[s.Name] = s.Why
			}
		}
		if !got.has(p) {
			continue
		}
		items, err := p.list()
		if err != nil {
			continue
		}
		got.markBases(items, p)
		for _, it := range items {
			for _, s := range it.Snaps {
				if len(s.remote) == 0 {
					continue
				}
				if a.Bases[p.ID] == nil {
					a.Bases[p.ID] = map[string]map[string][]string{}
				}
				if a.Bases[p.ID][it.Rel] == nil {
					a.Bases[p.ID][it.Rel] = map[string][]string{}
				}
				a.Bases[p.ID][it.Rel][s.Name] = s.remote
			}
		}
	}
	return a
}

// ---- Fetching back ----

// Restoring from a remote server: a copy it received from this one comes back as
// one send stream, the changes since the newest earlier snapshot both ends have
// (a full copy when there is none):
//
//	btrfs  into .snapshots/<rel>/, as a snapshot of <rel>
//	zfs    as a dataset of its own, <rel>_<snapshot>, read-only and unmounted, and
//	       always a full copy: an incremental one would tie it to the live dataset
//
// From there files or the whole thing are restored as from any other.

// fetch brings snapshot snap of rel back from pool on the server, and says where it
// is.
func (s *SendTo) fetch(pool, rel, snap string, to Pool, say func(string, ...any)) (string, error) {
	say("Restoring %s@%s from %s to %s", rel, snap, s.Name, to.ID)
	theirs, err := s.copiesOn(pool, rel)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(theirs, func(k known) bool { return k.name == snap })
	if i < 0 {
		return "", fmt.Errorf("%s has no copy %s@%s", s.Name, rel, snap)
	}
	request := []string{"get", pool, rel, snap}
	if to.FS == "zfs" {
		ds := to.dataset(rel) + "_" + snap
		if isDataset(ds + "@" + snap) {
			say("Already here: %s", snap)
			return ds + "@" + snap, nil
		}
		if isDataset(ds) {
			return "", fmt.Errorf("%s already exists", ds)
		}
		if err := makeParents(to.Root, rel); err != nil {
			return "", err
		}
		say("Fetching %s (full copy)", snap)
		err := pipe(long(s.ssh(loginWait, request...)...), long("zfs", "recv", "-u", "-o", "canmount=noauto", "-o", "readonly=on",
			"-o", "snapshot-browser:fetched="+rel, ds+"@"+snap))
		if err != nil {
			dropReceived(ds, snap, true)
			return "", s.notReceived(snap, err)
		}
		say("Done: %s is in %s", snap, ds)
		return ds + "@" + snap, nil
	}

	dir, err := snapDir(to.top(), rel, to.top())
	if err != nil {
		return "", err
	}
	cleanIncomplete(to.top())
	lock, err := receiving()
	if err != nil {
		return "", err
	}
	defer lock.Close()
	ours, err := to.knownOf(rel)
	if err != nil {
		return "", err
	}
	if have, _ := findBase(ours, theirs[i:i+1]); have != "" {
		say("Already here: %s", have)
		return dir + "/" + have, nil
	}
	if _, parent := findBase(ours, theirs[:i]); parent != "" {
		say("Fetching %s (changes since %s)", snap, parent)
		request = append(request, parent)
	} else {
		say("Fetching %s (full copy)", snap)
	}
	if err := receiveBtrfs(s.ssh(loginWait, request...), dir, snap); err != nil {
		return "", s.notReceived(snap, err)
	}
	say("Done: %s is in %s", snap, dir)
	return dir + "/" + snap, nil
}

func (s *SendTo) notReceived(snap string, err error) error {
	if told.Err() != nil {
		return errors.New("stopped before it finished; nothing was left half done")
	}
	return fmt.Errorf("receiving %s: %w", snap, s.explain(err))
}

// ---- The Remote tab's popup ----

// remoteCopies is what one server keeps for this one, and where each could come back
// to: the pools of its kind here.
func remoteCopies(q *request) (any, error) {
	s := loadRemotes().sendTo(q.Get("server"))
	if s == nil {
		return nil, errNoServer
	}
	var there inventory
	if err := s.ask(&there, "inventory", "restore"); err != nil {
		return nil, err
	}
	pools := map[string][]string{}
	for _, p := range q.pools {
		pools[p.FS] = append(pools[p.FS], p.ID)
	}
	// Bases: <pool>/<rel> => its pool there => the base, the newest copy its source
	// here still has. Live: pool => which of the copies are live here, so the popup
	// offers what fits.
	bases, live := map[string]map[string]string{}, map[string][]string{}
	for _, p := range q.pools {
		var items Items
		tried, is := false, []string{}
		there.each(func(pool, fs, rel string, c inventoryCopy) {
			if fs != p.FS {
				return
			}
			if !tried {
				items, _ = p.list()
				tried = true
			}
			if it := items.get(rel); it.isLive() && !slices.Contains(is, rel) {
				is = append(is, rel)
			}
			of, ok := strings.CutPrefix(c.From, p.ID+"/")
			if it := items.get(of); ok && it != nil {
				if both := sharedWith(it.Snaps, knownIn(c.IDs)); len(both) > 0 {
					if bases[c.From] == nil {
						bases[c.From] = map[string]string{}
					}
					bases[c.From][pool] = both[len(both)-1].there
				}
			}
		})
		if items != nil {
			live[p.ID] = is
		}
	}
	if len(there.Pools) == 0 {
		there.Pools = json.RawMessage("{}")
	}
	return object{"there": there.Pools, "pools": pools, "bases": bases, "live": live}, nil
}

// isLive: a subvolume or dataset of the pool's own, not only copies of one.
func (it *Item) isLive() bool { return it != nil && !it.Orphan && !it.Recv }

// restoreRemote fetches a copy, and what it builds on, back into a pool. action,
// once fetched: keep (only the snapshot), next (a writable copy beside the live one)
// or restore (a writable one where there is none). Nothing live is replaced: rolling
// back to it is done on the pool.
func restoreRemote(q *request) (any, error) {
	s := loadRemotes().sendTo(q.Get("server"))
	pool, rel, snap, action := q.Get("rpool"), q.Get("name"), q.Get("snap"), q.Get("action")
	to, ok := findPool(q.pools, q.Get("target"))
	if action == "" {
		action = "keep"
	}
	switch {
	case s == nil:
		return nil, errNoServer
	case !relRe.MatchString(rel):
		return nil, errors.New("Bad name")
	case !poolRe.MatchString(pool):
		return nil, errors.New("Bad pool")
	case !snapRe.MatchString(snap):
		return nil, errors.New("Bad snapshot name")
	case !ok:
		return nil, fmt.Errorf("%s is not a btrfs or zfs pool", q.Get("target"))
	case !slices.Contains([]string{"keep", "next", "restore"}, action):
		return nil, errors.New("Bad action")
	case unraid.Stopping():
		return nil, errArrayStopping
	}
	items, err := to.list()
	if err != nil {
		return nil, err
	}
	beside := strings.TrimPrefix(nextTo(to.top()+"/"+rel, to.top(), true), to.top()+"/")
	switch live := items.get(rel).isLive(); {
	case action == "restore" && (live || to.FS == "zfs" && isDataset(to.dataset(rel))):
		return nil, fmt.Errorf("%s already exists on %s", rel, to.ID)
	case action == "restore" && to.FS == "btrfs" && exists(to.top()+"/"+rel):
		return nil, fmt.Errorf("%s already exists", to.top()+"/"+rel)
	case action == "next" && !live:
		return nil, fmt.Errorf("%s is not on %s", rel, to.ID)
	case action == "next" && (items.get(beside) != nil || exists(to.top()+"/"+beside)):
		return nil, fmt.Errorf("%s already exists on %s", beside, to.ID)
	}
	if !q.task {
		return q.asTask("server", "rpool", "name", "snap", "target", "action"), nil
	}
	from, err := s.fetch(pool, rel, snap, to, q.say)
	if err != nil {
		return nil, err
	}
	what := rel + "@" + snap + " from " + s.Name
	switch action {
	case "next":
		if err := to.makeWritable(from, beside); err != nil {
			return nil, err
		}
		return message("Restored %s next to it, as %s", what, beside), nil
	case "restore":
		if to.FS == "btrfs" {
			if err := parents(to.top(), rel, ""); err != nil {
				return nil, err
			}
		}
		if err := to.makeWritable(from, rel); err != nil {
			return nil, err
		}
		return message("Restored %s to %s", what, to.ID), nil
	}
	return message("Fetched %s", what), nil
}

// makeWritable makes a subvolume or dataset of a snapshot.
func (p Pool) makeWritable(snap, rel string) error {
	if p.FS == "zfs" {
		_, err := run("zfs", "clone", "-p", "-o", "readonly=off", "-o", "canmount=on", snap, p.dataset(rel))
		return err
	}
	return snapInto(snap, p.top()+"/"+rel)
}

// serverList is what the tab shows: the lists, and this server's own key, made on
// first use so the tab always has it.
func serverList(q *request) (any, error) {
	key, err := ownKey()
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	pools := slices.Clone(q.pools)
	slices.SortFunc(pools, func(a, b Pool) int { return natural(a.ID, b.ID) })
	return struct {
		*Remotes
		Key   string     `json:"key"`
		Host  string     `json:"host"`
		Pools targetList `json:"pools"`
	}{loadRemotes(), key, host, kindsOf(pools)}, nil
}

// kindsOf: pool => btrfs or zfs.
func kindsOf(pools []Pool) targetList {
	list := targetList{}
	for _, p := range pools {
		list = append(list, [2]string{p.ID, p.FS})
	}
	return list
}

func setServers(q *request) (any, error) {
	if err := saveRemotes(q.json("servers"), q.json("send"), q.json("accept")); err != nil {
		return nil, err
	}
	return struct {
		OK bool `json:"ok"`
		*Remotes
	}{true, loadRemotes()}, nil
}

// testServer logs in and asks who it is: that checks the host, the port and that the
// other end accepts this server's key.
func testServer(q *request) (any, error) {
	s := loadRemotes().sendTo(q.Get("server"))
	if s == nil {
		return nil, errNoServer
	}
	info, err := s.info(loginWait)
	if err != nil {
		return nil, err
	}
	return struct {
		*Remotes
		OK   bool        `json:"ok"`
		Info *serverInfo `json:"info"`
	}{loadRemotes(), true, info}, nil
}

// targetsNow lists where Replicate can send to on remote servers. Each says what it
// offers now, so a pool added there shows up; one that does not answer in a few
// seconds keeps what it offered last.
func targetsNow(q *request) (any, error) {
	for _, s := range loadRemotes().Send {
		_, _ = s.info(4)
	}
	return object{"targets": loadRemotes().targets(q.Get("fs"))}, nil
}
