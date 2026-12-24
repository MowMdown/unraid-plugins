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
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== The sending end ========

// remotes.json: the remote servers. Each logs in as root with its own key, which may only run
// serve (below), so it can only reach its own copies on the pools picked for it.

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
	Name   string         `json:"name"`
	Host   string         `json:"host"`
	Port   int            `json:"port"`
	Offers byName[string] `json:"pools"`
}

// AcceptFrom is one that may send here, to the pools picked.
type AcceptFrom struct {
	Name    string   `json:"name"`
	Key     string   `json:"key"`
	Pools   []string `json:"pools"`
	From    string   `json:"from"` // only from these hosts, "" for any
	Enabled bool     `json:"enabled"`
}

// Remotes is all of it. Send and Accept go by what Servers says of one.
type Remotes struct {
	Servers []Server     `json:"servers"`
	Send    []SendTo     `json:"send"`
	Accept  []AcceptFrom `json:"accept"`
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
	var saved Remotes
	_ = json.Unmarshal(raw, &saved)
	r := &Remotes{append([]Server{}, saved.Servers...), []SendTo{}, []AcceptFrom{}}
	for _, to := range saved.Send {
		if s := r.server(to.Name); s != nil && s.Host != "" {
			r.Send = append(r.Send, SendTo{s.Name, s.Host, s.Port, to.Offers})
		}
	}
	for _, a := range saved.Accept {
		if s := r.server(a.Name); s != nil {
			a.Key = s.Key
			r.Accept = append(r.Accept, a)
		}
	}
	return r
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
	if err := writeJSON(remotesFile, r); err != nil {
		return fmt.Errorf("Cannot save the remote servers: %w", err)
	}
	return nil
}

// learn keeps the pools a server offers, for the Replicate targets.
func learn(name string, offered byName[string]) {
	_ = changeRemotes(func(r *Remotes) error {
		s := r.sendTo(name)
		if s == nil || maps.Equal(s.Offers, offered) {
			return nil
		}
		s.Offers = offered
		return r.write()
	})
}

// targets lists the pools of a kind on remote servers, as Replicate has them:
// remote:<server>:<pool> => how it shows.
func (r *Remotes) targets(fs string) byName[string] {
	list := byName[string]{}
	for _, s := range r.Send {
		for pool, kind := range s.Offers {
			if kind == fs {
				list["remote:"+s.Name+":"+pool] = s.Name + ":" + unraid.DriveName(pool)
			}
		}
	}
	return list
}

// ---- Saving what the Remote tab sends ----

var (
	serverNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	hostRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`)
	// from= in authorized_keys: hosts, IPs, CIDRs, * and ?, ! to exclude; comma
	// separated.
	fromRe = regexp.MustCompile(`^(!?[A-Za-z0-9.:*?/-]+(,!?[A-Za-z0-9.:*?/-]+)*)?$`)
)

// setServers checks and saves the lists, then rewrites authorized_keys. Send and accept go by
// rows of the server list, as the names may just have changed.
func setServers(q *request) (any, error) {
	var servers []Server
	var send []int
	var accept []acceptRow
	if err := q.read("servers", &servers, "send", &send, "accept", &accept); err != nil {
		return nil, err
	}
	if err := saveRemotes(servers, send, accept, q.pools); err != nil {
		return nil, err
	}
	return struct {
		OK bool `json:"ok"`
		*Remotes
	}{true, loadRemotes()}, nil
}

type acceptRow struct {
	Server int `json:"server"`
	AcceptFrom
}

func saveRemotes(servers []Server, send []int, accept []acceptRow, pools []Pool) error {
	return changeRemotes(func(old *Remotes) error {
		r := &Remotes{}
		mine, err := ownKey()
		if err == nil {
			err = r.setServers(servers, old, parseKey(mine))
		}
		if err == nil {
			err = r.setSend(send, old)
		}
		if err == nil {
			err = r.setAccept(accept, old, pools)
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
func (r *Remotes) setServers(rows []Server, old *Remotes, mine string) error {
	named, taken := map[string]string{}, map[string]string{} // by key
	for _, s := range old.Servers {
		if key := parseKey(s.Key); key != "" {
			named[key] = s.Name
		}
	}
	r.Servers = []Server{}
	for i, s := range rows {
		row, key, name := fmt.Sprintf("Server %d", i+1), parseKey(s.Key), keyName(s.Key)
		if name == "" {
			name = named[key]
		}
		s.Name, s.Key = name, key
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

func (r *Remotes) setSend(rows []int, old *Remotes) error {
	r.Send = []SendTo{}
	for _, i := range rows {
		if i < 0 || i >= len(r.Servers) {
			return errNoServer
		}
		s := r.Servers[i]
		if s.Host == "" {
			return fmt.Errorf("Give %s a host to send to it", s.Name)
		}
		// What it offers stays known until the next login says otherwise.
		to := SendTo{s.Name, s.Host, s.Port, nil}
		if was := old.sendTo(s.Name); was != nil {
			to.Offers = was.Offers
		}
		r.Send = append(r.Send, to)
	}
	return nil
}

func (r *Remotes) setAccept(rows []acceptRow, old *Remotes, pools []Pool) error {
	r.Accept = []AcceptFrom{}
	for _, row := range rows {
		if row.Server < 0 || row.Server >= len(r.Servers) {
			return errNoServer
		}
		s, a := r.Servers[row.Server], row.AcceptFrom
		a.Name, a.Key, a.From = s.Name, s.Key, strings.Join(strings.Fields(a.From), "")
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
	// One login per server is shared, and closes after 10 minutes without requests. The socket is our
	// own: a shell opened by hand must never go over a login that can only run serve.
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

// parseKey checks a pasted public key and returns its type and key, "" when it is none. Comment
// and options are dropped, so nothing sneaks into authorized_keys.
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

var (
	// A line of ours ends in snapshot-browser@<server> (older versions: with a :).
	ourKeyRe = regexp.MustCompile(` snapshot-browser[@:]\S+$`)
	// Legacy: the lines older versions put around ours.
	oldBlockRe = regexp.MustCompile(`^# (BEGIN|END) snapshot-browser paired servers`)
)

// syncAuthorizedKeys rewrites our lines in root's authorized_keys to hold exactly
// the enabled servers; all others are kept.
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
	keys := []string{}
	for _, l := range lines(old) {
		if l = strings.TrimSuffix(l, "\r"); l != "" && !ourKeyRe.MatchString(l) && !oldBlockRe.MatchString(l) {
			keys = append(keys, l)
		}
	}
	for _, a := range accept {
		if l := a.authLine(); l != "" {
			keys = append(keys, l)
		}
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
	return fmt.Sprintf(`command="%s serve %s",restrict%s %s snapshot-browser@%s`, unraid.Engine(), a.Name, only, key, a.Name)
}

// ---- Requests ----

// ssh is the command line that has a server do a request, with so many seconds to log in. Each
// argument is URL-encoded, as serve splits them on spaces.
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
	Pools    byName[offered] `json:"pools"`
}

type offered struct {
	FS   string  `json:"fs"`
	Free float64 `json:"free"` // bytes, 0 when not known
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
	s.Offers = byName[string]{}
	for pool, o := range info.Pools {
		s.Offers[pool] = o.FS
	}
	learn(s.Name, s.Offers)
	return &info, nil
}

// forgetHost takes a server's host key out of known_hosts and closes its login, so the next one
// takes the key it answers with (a new address, or a reinstall).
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

// there is a pool on a remote server as the target of a replication. zfs holds the last autosnap
// sent, so the base stays; on btrfs its name says so (markBase).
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
	// One at a time per source and target: the other end drops an uncommitted copy when the next send
	// of it starts, which must not be one still going.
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
	switch kind := t.Offers[t.pool]; kind {
	case r.from.FS:
	case "":
		return nil, fmt.Errorf("%s does not offer %s to this server (or it is not mounted there)", t.Name, unraid.Mountpoint(t.pool))
	default:
		return nil, fmt.Errorf("%s on %s is %s, not %s", unraid.Mountpoint(t.pool), t.Name, kind, r.from.FS)
	}
	t.space = int64(info.Pools[t.pool].Free)
	if r.from.FS == "zfs" {
		if err := r.sendRaw(); err != nil {
			return nil, err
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
	var answer inventoryCopy
	if err := s.ask(&answer, "list", pool, rel); err != nil {
		return nil, err
	}
	if answer.IDs == nil {
		return nil, fmt.Errorf("%s %s", s.Name, otherVersion)
	}
	return answer.IDs, nil
}

func (t *there) receive(r *replication, send []string, snap string) error {
	request := []string{"recv", t.pool, r.rel, snap, r.from.FS, "-", r.source()}
	if r.there != "" {
		request[5] = r.there
	}
	if t.aside {
		request = append(request, "aside")
	}
	count, ended := showMoving(t.Name, r.source(), true)
	got, err := t.stream(send, request, count)
	ended(err)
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
	r.say("  received %s on %s (%s)", unbased(snap), t.name(), size(got.Size))
	if done.Aside != "" {
		r.say("  the old copy is kept on %s as %s", t.Name, done.Aside)
	}
	t.aside = false
	if r.from.FS == "zfs" && !r.noHold && strings.HasPrefix(snap, "autosnap_") {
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
func (t *there) stream(send, request []string, count io.Writer) (got arrived, err error) {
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
	n, broken := io.CopyBuffer(io.MultiWriter(in, sum, count), out, make([]byte, 1<<20))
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

// The base for the next send is the newest copy on a remote server that is here too, found by
// comparing what is on both, never by name or a record kept here.

// pair is a snapshot both ends have, by its name on each.
type pair struct{ here, there string }

// sharedWith lists the snapshots here that a server has too, in the order they arrived there: the
// last is the base. A btrfs one received here can be known there by its source's uuid.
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
	Of  string  `json:"of"`
	On  string  `json:"on"`
	IDs copyIDs `json:"ids"`
}

// silent is a server that did not answer, or not for every pool.
type silent struct {
	Name  string   `json:"name"`
	Why   string   `json:"why"`
	Kinds []string `json:"kinds"` // of its pools
}

// inventory is a server's answer to that: pool => what it holds. Missing: pools it offers
// that are not mounted there now, so their copies are unknown.
type inventory struct {
	Protocol int                   `json:"protocol"`
	Pools    byName[inventoryPool] `json:"pools"`
	Missing  []string              `json:"missing"`
}

type inventoryPool struct {
	FS     string                `json:"fs"`
	Copies byName[inventoryCopy] `json:"copies"` // rel => its copies
}

type inventoryCopy struct {
	From  string   `json:"from,omitempty"`
	Snaps []string `json:"snaps"`
	IDs   copyIDs  `json:"ids"`
}

// copyIDs are the copies of one, oldest first. In JSON: snapshot => the id of the one it
// was sent from.
type copyIDs []known

func (c copyIDs) MarshalJSON() ([]byte, error) {
	return inOrder(c, func(k known) (string, any) { return k.name, k.ids[0] })
}

func (c *copyIDs) UnmarshalJSON(raw []byte) error {
	*c = copyIDs{}
	return readInOrder(raw, func(name, id string) { *c = append(*c, known{name, []string{id}}) })
}

var (
	remoteCopiesFile = unraid.Run("remote-copies.json")
	lastAsked        *copiesThere // by this run
)

// askCopies asks each server sent to. An answer is reused for a minute, and a whole one is saved
// for the pages. why (refresh or prune) is for the syslog there.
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
				quiet.Kinds = slices.Collect(maps.Values(s.Offers))
			}
			got.Unknown = append(got.Unknown, quiet)
		}
		if err == nil && there.Protocol == protocol {
			for pool, p := range there.Pools {
				for _, c := range p.Copies {
					got.Copies = append(got.Copies, copied{c.From, s.Name + "/" + pool, c.IDs})
				}
			}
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

// savedCopies is the last whole answer, however old, so opening a page logs in nowhere. nil when
// something was sent since, or the servers sent to have changed.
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
		both := sharedWith(it.Snaps, one.IDs)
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

// allBases is what the pages show of them, fetched after their tables, so a server that is off
// never holds those up. Asked now with refresh, or when no answer is saved.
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

// Restoring from a remote server: on btrfs a copy comes back into .snapshots/<rel>, on zfs as a
// dataset <rel>_<snapshot>, always in full: an incremental one would tie it to the live one.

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
	// Bases: <pool>/<rel> => its pool there => the newest copy its source here still has.
	// Live: pool => which of the copies are live here.
	bases, live, lists := map[string]map[string]string{}, map[string][]string{}, map[string]Items{}
	for pool, held := range there.Pools {
		for _, p := range q.pools {
			if p.FS != held.FS {
				continue
			}
			if live[p.ID] == nil {
				lists[p.ID], _ = p.list()
				live[p.ID] = []string{}
			}
			for rel, c := range held.Copies {
				if lists[p.ID].get(rel).isLive() && !slices.Contains(live[p.ID], rel) {
					live[p.ID] = append(live[p.ID], rel)
				}
				of, ok := strings.CutPrefix(c.From, p.ID+"/")
				it := lists[p.ID].get(of)
				if !ok || it == nil {
					continue
				}
				if both := sharedWith(it.Snaps, c.IDs); len(both) > 0 {
					if bases[c.From] == nil {
						bases[c.From] = map[string]string{}
					}
					bases[c.From][pool] = both[len(both)-1].there
				}
			}
		}
	}
	return object{"there": there.Pools, "pools": pools, "bases": bases, "live": live}, nil
}

// isLive: a subvolume or dataset of the pool's own, not only copies of one.
func (it *Item) isLive() bool { return it != nil && !it.Orphan && !it.Recv }

// restoreRemote fetches a copy and what it builds on. action: keep (only the snapshot), next (a
// writable copy beside the live one) or restore (where there is none). Replaces nothing live.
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
		return nil, errBadName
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
	pools := byName[string]{}
	for _, p := range q.pools {
		pools[p.ID] = p.FS
	}
	return struct {
		*Remotes
		Key   string         `json:"key"`
		Host  string         `json:"host"`
		Pools byName[string] `json:"pools"`
	}{loadRemotes(), key, host, pools}, nil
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

// targetsNow lists where Replicate can send to on remote servers, by what each offers now. One
// that does not answer in a few seconds keeps what it offered last.
func targetsNow(q *request) (any, error) {
	for _, s := range loadRemotes().Send {
		_, _ = s.info(4)
	}
	return object{"targets": loadRemotes().targets(q.Get("fs"))}, nil
}

// ======== The receiving end ========

// server answers a remote server: sshd runs only serve for its key, with the request in
// SSH_ORIGINAL_COMMAND. The README lists the requests; change them only together with protocol.
type server struct {
	peer  string
	acc   *AcceptFrom
	pools []Pool

	Pool      // the one this request is for
	rel, snap string
	staged    bool // zfs: the copy worked on is at stage()
}

func serve(peer, request string) error {
	if err := checkSaved(); err != nil {
		return err
	}
	s := &server{peer: peer, pools: mountedPools()}
	if s.acc = loadRemotes().acceptFrom(peer); s.acc == nil || !s.acc.Enabled || !serverNameRe.MatchString(peer) {
		return errors.New("this server is not accepting copies from you")
	}
	if unraid.Stopping() {
		return errors.New("the array is stopping here; try again later")
	}
	args := []string{}
	for _, word := range strings.Fields(request) {
		a, err := url.PathUnescape(word)
		if err != nil {
			return errors.New("bad request")
		}
		args = append(args, a)
	}
	next := func() string {
		if len(args) == 0 {
			return ""
		}
		a := args[0]
		args = args[1:]
		return a
	}
	verb := next()
	switch verb {
	case "info":
		s.note("check connection and pools")
		return answer(s.info())
	case "inventory":
		why := map[string]string{"refresh": "refresh snapshots", "prune": "check snapshots before pruning there",
			"restore": "list snapshots to restore"}[next()]
		if why == "" {
			why = "list snapshots"
		}
		s.note(why)
		all, err := s.inventory()
		if err != nil {
			return err
		}
		return answer(all)
	}
	// Everything else names the pool first, then the copy.
	if err := s.usePool(next()); err != nil {
		return err
	}
	var err error
	if s.rel, err = s.relArg(next()); err != nil {
		return err
	}
	if verb == "list" {
		s.note("compare snapshots of " + s.rel + " on " + s.ID)
		have, err := s.mine()
		if err != nil {
			return err
		}
		return answer(inventoryCopy{Snaps: have.names(), IDs: have})
	}
	if s.snap, err = snapArg(next()); err != nil {
		return err
	}
	// A commit is the end of a recv, so not said.
	if says := map[string]string{"recv": "receive %s on %s", "get": "send back %s from %s", "delete": "prune %s on %s"}[verb]; says != "" {
		s.note(fmt.Sprintf(says, s.rel+"@"+s.snap, s.ID))
	}
	switch verb {
	case "recv":
		return s.receive(next(), next(), next(), next())
	case "commit":
		return s.commit(next() + " " + strings.ToLower(next()))
	case "get":
		return s.sendBack(next())
	case "delete":
		return s.prune()
	}
	return errors.New("unknown request")
}

func answer(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

// note says in the syslog here what the sender asked for, in plain words.
func (s *server) note(what string) { syslog("%s: %s", s.peer, what) }

// usePool picks one of the pools offered to the sender. Only one mounted right now:
// with it missing its folder would be in RAM.
func (s *server) usePool(id string) error {
	if !slices.Contains(s.acc.Pools, id) {
		return fmt.Errorf("%s is not offered to you here", id)
	}
	p, ok := findPool(s.pools, id)
	if !ok {
		return fmt.Errorf("%s is not mounted here right now", id)
	}
	s.Pool = p
	return nil
}

var snapRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$`)

func (s *server) relArg(rel string) (string, error) {
	if !relRe.MatchString(rel) {
		return "", errBadName
	}
	return rel, nil
}

func snapArg(snap string) (string, error) {
	if !snapRe.MatchString(snap) || len(snap) > 200 {
		return "", errors.New("bad snapshot name")
	}
	return snap, nil
}

// ---- What is here ----

func (s *server) ds() string  { return s.Root + "/" + s.peer + "/" + s.rel }
func (s *server) dir() string { return snapPath(s.top(), s.peer+"/"+s.rel) }

// mark is the file beside a btrfs copy until it is committed. It holds its
// "<size> <sha256>" once it has all been received.
func (s *server) mark() string { return markOf(s.dir() + "/" + s.snap) }

// stage is where a zfs full copy that will take rel's place is received: a name no
// sender can ask for, and not a copy of anything until its commit.
func (s *server) stage() string { return path.Dir(s.ds()) + "/." + path.Base(s.ds()) + ".receiving" }

func (r copyIDs) names() []string {
	names := []string{}
	for _, k := range r {
		names = append(names, k.name)
	}
	return names
}

func (r copyIDs) has(snap string) bool {
	return slices.ContainsFunc(r, func(k known) bool { return k.name == snap })
}

// received lists the sender's finished copies on the pool: rel => snapshots, by the ids they have
// there. A listing that fails is an error, not "none": the sender prunes by this.
func (s *server) received() (map[string]copyIDs, error) {
	copies := map[string]copyIDs{}
	if s.FS == "zfs" {
		from := s.Root + "/" + s.peer
		if !isDataset(from) {
			return copies, nil
		}
		out, err := run("zfs", "list", "-H", "-p", "-o", "name,guid,snapshot-browser:pending", "-t", "snapshot", "-s", "createtxg", "-r", from)
		for _, l := range lines(out) {
			f := append(strings.Split(l, "\t"), "", "")
			ds, snap, _ := strings.Cut(f[0], "@")
			if rel, ok := strings.CutPrefix(ds, from+"/"); ok && f[2] == "-" {
				copies[rel] = append(copies[rel], known{snap, []string{f[1]}})
			}
		}
		return copies, err
	}
	all, err := s.subvols("-R", "-r")
	for _, sv := range all {
		of, snap, _ := sv.split()
		if rel, ok := strings.CutPrefix(of, s.peer+"/"); ok && sv.received != "" && !exists(markOf(s.top()+"/"+sv.path)) {
			copies[rel] = append(copies[rel], known{snap, []string{sv.received}})
		}
	}
	return copies, err
}

// from is the tag on the copies of rel here, "" when there is none.
func (s *server) from(rel string) string {
	if s.FS == "btrfs" {
		return s.Pool.from(s.peer + "/" + rel)
	}
	tag, _ := zfsGet(s.Root+"/"+s.peer+"/"+rel, "snapshot-browser:from")
	return tag
}

// mine lists the finished copies of rel, none when rel is something else here, so the sender
// never builds on, fetches or prunes what is not its own.
func (s *server) mine() (copyIDs, error) {
	if !strings.HasPrefix(s.from(s.rel), s.peer+":") {
		return copyIDs{}, nil
	}
	copies, err := s.received()
	return append(copyIDs{}, copies[s.rel]...), err
}

// sentHere is mine, for requests that make no sense for anything else.
func (s *server) sentHere() (copyIDs, error) {
	if !strings.HasPrefix(s.from(s.rel), s.peer+":") {
		return nil, fmt.Errorf("%s here did not come from you", s.rel)
	}
	return s.mine()
}

// inUse says whether rel here holds something with no tag: a share or snapshots of this server's
// own. Folders that lead to copies inside rel, and a copy cut off, don't count.
func (s *server) inUse() bool {
	if s.FS == "zfs" {
		return isDataset(s.ds())
	}
	return exists(s.top()+"/"+s.peer+"/"+s.rel) || s.holdsCopies()
}

// holdsCopies: one cut off doesn't count.
func (s *server) holdsCopies() bool {
	if s.FS == "zfs" {
		return isDataset(s.ds())
	}
	entries, _ := os.ReadDir(s.dir())
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		copy := s.dir() + "/" + e.Name()
		return e.Name()[0] != '.' && isSubvolume(copy) && !exists(markOf(copy))
	})
}

// uncommitted lists the copies of rel that arrived but were never committed, as the
// sender was cut off before it could.
func (s *server) uncommitted() []string {
	snaps := []string{}
	if s.FS == "zfs" {
		out, _ := run("zfs", "list", "-H", "-o", "name,snapshot-browser:pending", "-t", "snapshot", "-d", "1", s.ds())
		for _, l := range lines(out) {
			name, pending, _ := strings.Cut(l, "\t")
			if _, snap, _ := strings.Cut(name, "@"); pending != "-" {
				snaps = append(snaps, snap)
			}
		}
		return snaps
	}
	entries, _ := os.ReadDir(s.dir())
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".receiving")
		if st, err := e.Info(); ok && err == nil && name[0] == '.' && st.Size() > 0 {
			snaps = append(snaps, name[1:])
		}
	}
	return snaps
}

// drop takes away one copy (and a btrfs one's mark).
func (s *server) drop(snap string) {
	switch {
	case s.staged:
		s.dropStage()
	case s.FS == "zfs":
		// A dataset made by this receive goes whole; otherwise the snapshot.
		out, _ := run("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", s.ds())
		if strings.TrimSpace(out) == s.ds()+"@"+snap {
			_, _ = run("zfs", "destroy", "-r", s.ds())
		} else {
			_, _ = run("zfs", "destroy", s.ds()+"@"+snap)
		}
	default:
		dropBtrfs(s.dir() + "/" + snap)
	}
}

func (s *server) dropStage() {
	if isDataset(s.stage()) {
		_, _ = run("zfs", "destroy", "-r", s.stage())
	}
}

// ---- Requests ----

func (s *server) info() any {
	host, _ := os.Hostname()
	pools := byName[offered]{}
	for _, id := range s.acc.Pools {
		if p, ok := findPool(s.pools, id); ok {
			pools[id] = offered{p.FS, float64(freeSpace(p.top()))}
		}
	}
	return serverInfo{protocol, s.peer, host, pools}
}

// inventory is what the sender has here, pool by pool.
func (s *server) inventory() (any, error) {
	all := inventory{protocol, byName[inventoryPool]{}, []string{}}
	for _, id := range s.acc.Pools {
		if s.usePool(id) != nil {
			all.Missing = append(all.Missing, id)
			continue
		}
		have, err := s.received()
		if err != nil {
			return nil, err
		}
		copies := byName[inventoryCopy]{}
		for rel, snaps := range have {
			if from, ok := strings.CutPrefix(s.from(rel), s.peer+":"); ok {
				copies[rel] = inventoryCopy{from, snaps.names(), snaps}
			}
		}
		if len(copies) > 0 {
			all.Pools[id] = inventoryPool{s.FS, copies}
		}
	}
	return all, nil
}

// receive takes a copy in. It counts only after a commit with the same size and sha256: a cut
// connection can look like a normal end of input here.
func (s *server) receive(kind, parent, from, aside string) error {
	if kind != s.FS {
		return fmt.Errorf("%s here is %s; a %s copy cannot go there", s.ID, s.FS, kind)
	}
	var err error
	if parent == "-" {
		parent = ""
	} else if parent, err = snapArg(parent); err != nil {
		return err
	}
	if from, err = s.relArg(from); err != nil {
		return err
	}
	from = s.peer + ":" + from
	// Only into a rel that holds this very source's copies, or nothing yet: never among another's, or
	// next to a share of this server's own.
	tag := s.from(s.rel)
	if tag != from && !s.holdsCopies() {
		tag = "" // its last copy is gone
	}
	if tag != from && s.FS == "zfs" && onlyChildren(s.ds()) {
		return fmt.Errorf(childrenOnly, s.ID)
	}
	if tag != "" && tag != "-" && tag != from {
		return fmt.Errorf("%s on %s here holds copies of something else; send it to another pool there, or remove them on this server", s.rel, s.ID)
	}
	if (tag == "" || tag == "-") && s.inUse() {
		return fmt.Errorf("%s on %s here is in use by this server (a share or its snapshots); send it to another pool there", s.rel, s.ID)
	}
	// A copy left uncommitted by an earlier try that was cut off: the sender never
	// builds on one, and runs one replication of a rel at a time, so it goes.
	for _, snap := range s.uncommitted() {
		s.drop(snap)
	}
	if s.FS == "zfs" {
		s.dropStage()
	}
	copies, err := s.received()
	if err != nil {
		return err
	}
	have, replaces := copies[s.rel], s.FS == "zfs" && parent == "" && aside == "aside"
	if have.has(unbased(s.snap)) && !replaces {
		return fmt.Errorf("%s@%s is already here", s.rel, s.snap)
	}
	if parent != "" && !have.has(parent) {
		return fmt.Errorf("%s@%s is not here, so changes since it cannot be received", s.rel, parent)
	}
	var argv []string
	if s.FS == "zfs" {
		argv, err = s.zfsReceive(parent, replaces)
	} else {
		cleanIncomplete(s.top())
		// Held until this ends.
		var lock *os.File
		if lock, err = receiving(); err == nil {
			defer lock.Close()
			argv, err = s.btrfsReceive()
		}
	}
	if err != nil {
		return err
	}
	count, done := showMoving(s.peer, label(s.ID, s.rel), false)
	got, err := takeIn(argv, count)
	done(err)
	if err != nil {
		s.drop(s.snap)
		s.lost(err)
		if unraid.Stopping() {
			return errors.New("its array is stopping")
		}
		return fmt.Errorf("receiving %s@%s failed: %w", s.rel, s.snap, err)
	}
	// From here a hang-up doesn't take the copy away: it is out of use until the
	// commit, and the next receive drops it.
	if err := s.pend(fmt.Sprintf("%d %s", got.Size, got.SHA256), from); err != nil {
		s.drop(s.snap)
		return err
	}
	return answer(got)
}

// zfsReceive and btrfsReceive make ready for a receive and return its command.
func (s *server) zfsReceive(parent string, replaces bool) ([]string, error) {
	first := []string{"zfs", "recv", "-u", "-o", "canmount=noauto", "-o", "readonly=on"}
	switch {
	case isDataset(s.ds()) && parent != "":
		// Dropping an uncommitted copy leaves its changes, and zfs only receives on top of an unchanged
		// snapshot. While it is read-only nobody else changed it.
		if ro, _ := zfsGet(s.ds(), "readonly"); ro == "on" {
			_, _ = run("zfs", "rollback", s.ds()+"@"+parent)
		}
		return []string{"zfs", "recv", "-u", s.ds() + "@" + s.snap}, nil
	case isDataset(s.ds()) && replaces:
		s.staged = true
		return append(first, s.stage()+"@"+s.snap), nil
	case isDataset(s.ds()):
		return nil, fmt.Errorf("%s already exists here; it can only take changes since a snapshot it has", s.ds())
	case parent != "":
		return nil, fmt.Errorf("%s is not here", s.ds())
	}
	if err := makeParents(s.Root, s.peer+"/"+s.rel); err != nil {
		return nil, err
	}
	return append(first, s.ds()+"@"+s.snap), nil
}

// makeParents makes the missing datasets above <root>/<rel> with canmount=off: mounted, they
// would show up as a share or cover a folder of that name.
func makeParents(root, rel string) error {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		root += "/" + part
		if !isDataset(root) {
			if _, err := run("zfs", "create", "-o", "canmount=off", root); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *server) btrfsReceive() ([]string, error) {
	if err := makeStore(s.top()); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return nil, err
	}
	for _, name := range []string{s.snap, unbased(s.snap)} {
		if copy := s.dir() + "/" + name; exists(copy) {
			return nil, fmt.Errorf("%s already exists", copy)
		}
	}
	return []string{"btrfs", "receive", "-q", s.dir()}, os.WriteFile(s.mark(), nil, 0o644)
}

// moving is what javascript/footer.js shows of a copy that is coming in or going out. At is the
// time here, as a page also gets the last message sent before it was opened.
type moving struct {
	ID    int    `json:"id"`
	At    int64  `json:"at"`
	Peer  string `json:"peer"`
	Back  bool   `json:"back"` // to the peer
	Name  string `json:"name"`
	Size  string `json:"size"`
	Speed string `json:"speed"`          // a second
	Done  string `json:"done,omitempty"` // ok or failed
}

type counter struct{ atomic.Int64 }

func (c *counter) Write(b []byte) (int, error) { c.Add(int64(len(b))); return len(b), nil }

// showMoving tells the open pages every 2 seconds how much went to count, and at done how it
// ended. The copy never waits for that.
func showMoving(peer, name string, back bool) (count *counter, done func(err error)) {
	const every = 2 // seconds
	count = &counter{}
	show := func(speed int64, done string) {
		raw, _ := json.Marshal(moving{os.Getpid(), time.Now().Unix(), peer, back, name, size(count.Load()), size(speed), done})
		_ = unraid.Publish("snapshot-browser-moving", string(raw))
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(every * time.Second)
		defer tick.Stop()
		for last := int64(0); ; {
			select {
			case <-stop:
				return
			case <-tick.C:
				now := count.Load()
				show((now-last)/every, "")
				last = now
			}
		}
	}()
	return count, func(err error) {
		close(stop)
		<-stopped
		if err != nil {
			show(0, "failed")
		} else {
			show(0, "ok")
		}
	}
}

// quietFor is how long nothing may arrive before the sender counts as gone. One that lost its power
// says nothing any more, and its next try can't have this copy while it is waited for.
const quietFor = 10 * time.Minute

var errQuiet = errors.New("nothing received for 10 minutes, dropped the unfinished copy")

// takeIn feeds the stream on stdin to a command. The sender gone (sshd hangs up) or
// the array stopping ends the command.
func takeIn(argv []string, count io.Writer) (arrived, error) {
	cmd := long(argv...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return arrived{}, err
	}
	wait, err := begin(cmd)
	if err != nil {
		return arrived{}, err
	}
	quiet := time.NewTimer(quietFor)
	defer quiet.Stop()
	type result struct {
		arrived
		err error
	}
	copied := make(chan result, 1)
	go func() {
		sum := sha256.New()
		n, err := io.CopyBuffer(io.MultiWriter(heard{quiet}, in, sum, count), os.Stdin, make([]byte, 1<<20))
		_ = in.Close()
		copied <- result{arrived{n, hex.EncodeToString(sum.Sum(nil))}, err}
	}()
	select {
	case got := <-copied:
		if err := wait(); err != nil {
			return got.arrived, err
		}
		if got.Size == 0 {
			return got.arrived, errors.New("nothing arrived")
		}
		return got.arrived, got.err
	case <-told.Done(): // a read that waits for the sender can't be broken off
		_ = wait()
		return arrived{}, errStopping
	case <-quiet.C:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = wait()
		return arrived{}, errQuiet
	}
}

// heard starts the wait for the next data again when some arrives.
type heard struct{ quiet *time.Timer }

func (h heard) Write(b []byte) (int, error) {
	h.quiet.Reset(quietFor)
	return len(b), nil
}

// pend keeps a copy out of use until it is committed with sum, its
// "<size> <sha256>", and tags it with where it came from.
func (s *server) pend(sum, from string) error {
	if s.FS == "btrfs" {
		err := os.WriteFile(s.mark(), []byte(sum), 0o644)
		if err == nil {
			err = os.WriteFile(s.dir()+"/"+fromNote, []byte(from+"\n"), 0o644)
		}
		if err == nil {
			// On disk before the sender hears it arrived, see keep.
			err = syncBtrfs(s.top())
		}
		return err
	}
	ds := s.ds()
	if s.staged {
		ds = s.stage()
	}
	if _, err := run("zfs", "set", "snapshot-browser:pending="+sum, ds+"@"+s.snap); err != nil || s.staged {
		return err // one that takes the old copy's place is tagged by swap
	}
	_, err := run("zfs", "set", "snapshot-browser:from="+from, ds)
	return err
}

// commit keeps the copy if sum is what arrived.
func (s *server) commit(sum string) error {
	got := ""
	if s.FS == "zfs" {
		pending := func(ds string) string {
			v, _ := zfsGet(ds+"@"+s.snap, "snapshot-browser:pending")
			return strings.TrimPrefix(v, "-")
		}
		got = pending(s.stage())
		s.staged = got != ""
		if !s.staged {
			got = pending(s.ds())
		}
	} else {
		raw, _ := os.ReadFile(s.mark())
		got = strings.TrimSpace(string(raw))
	}
	// A copy already committed is not waiting: a repeated commit leaves it be.
	if got == "" {
		return fmt.Errorf("%s@%s is not waiting for a commit", s.rel, s.snap)
	}
	if got != sum {
		s.drop(s.snap)
		err := errors.New("the copy did not arrive whole")
		s.lost(err)
		return err
	}
	if s.staged {
		old, err := s.swap()
		if err != nil {
			return err
		}
		s.kept(got)
		return answer(object{"ok": true, "aside": old})
	}
	var err error
	if s.FS == "zfs" {
		_, err = run("zfs", "inherit", "snapshot-browser:pending", s.ds()+"@"+s.snap)
	} else {
		err = keep(s.dir() + "/" + s.snap)
	}
	if err != nil {
		return err
	}
	s.kept(got)
	return answer(object{"ok": true})
}

// lost and kept say how a receive ended. Lost is only a warning: the sender may have been stopped,
// and gives an alert itself.
func (s *server) lost(err error) {
	if told.Err() != nil {
		err = errors.New("the sender stopped, or the connection was lost")
	}
	report(unraid.Message{Key: s.key(), What: "Receive Failed", End: unraid.CutOff,
		More: fmt.Sprintf("%s@%s from %s to %s did not finish: %v", s.rel, s.snap, s.peer, s.ID, err)})
}

// sum starts with the size.
func (s *server) kept(sum string) {
	bytes, _, _ := strings.Cut(sum, " ")
	n, _ := strconv.ParseInt(bytes, 10, 64)
	report(unraid.Message{Key: s.key(), What: "Snapshot Received",
		More: fmt.Sprintf("%s@%s from %s to %s (%s)", s.rel, unbased(s.snap), s.peer, s.ID, size(n))})
}

func (s *server) key() string { return "recv:" + s.peer + ":" + label(s.ID, s.rel) }

// swap puts the full copy received at stage() in rel's place and returns the old one's new name,
// <rel>.old-<time>. Copies of datasets inside rel stay.
func (s *server) swap() (string, error) {
	tag := func(ds, from string) error {
		_, err := run("zfs", "set", "snapshot-browser:from="+from, ds)
		return err
	}
	from, suffix := s.from(s.rel), ".old-"+stamp()
	live, old := s.ds(), s.ds()+suffix
	// Its tag follows its name first, so it never passes for the new copy.
	if err := tag(live, from+suffix); err != nil {
		return "", err
	}
	_, err := run("zfs", "rename", live, old)
	if err == nil {
		if err = tag(s.stage(), from); err == nil {
			_, err = run("zfs", "rename", s.stage(), live)
		}
		if err != nil {
			_, _ = run("zfs", "rename", old, live)
		}
	}
	if err != nil {
		_ = tag(live, from)
		s.dropStage()
		return "", fmt.Errorf("cannot rename the old copy of %s, nothing changed: %w", s.rel, err)
	}
	if _, err := run("zfs", "inherit", "snapshot-browser:pending", live+"@"+s.snap); err != nil {
		return "", err
	}
	out, _ := run("zfs", "list", "-H", "-o", "name", "-d", "1", old)
	for _, ds := range lines(out) {
		if ds != old {
			_, _ = run("zfs", "rename", ds, live+"/"+path.Base(ds))
		}
	}
	return s.rel + suffix, nil
}

// sendBack sends a copy back, as the changes since parent when there is one.
func (s *server) sendBack(parent string) error {
	have, err := s.sentHere()
	if err != nil {
		return err
	}
	for _, snap := range []string{s.snap, parent} {
		if snap != "" && !have.has(snap) {
			return fmt.Errorf("no copy %s@%s here", s.rel, snap)
		}
	}
	// zfs: raw, so an encrypted copy goes back still encrypted.
	argv, at := []string{"zfs", "send", "-w"}, s.ds()+"@"
	if s.FS == "btrfs" {
		argv, at = []string{"btrfs", "send", "-q"}, s.dir()+"/"
		if parent != "" {
			argv = append(argv, "-p", at+parent)
		}
	} else if parent != "" {
		argv = append(argv, "-i", "@"+parent)
	}
	count, done := showMoving(s.peer, label(s.ID, s.rel), true)
	cmd := long(append(argv, at+s.snap)...)
	cmd.Stdout, cmd.Stderr = io.MultiWriter(os.Stdout, count), os.Stderr
	err = cmd.Run()
	done(err)
	return err
}

// prune is by the sender's schedule. Never the newest copy, which the next send
// builds on.
func (s *server) prune() error {
	have, err := s.sentHere()
	if err != nil {
		return err
	}
	if !have.has(s.snap) {
		return answer(object{"ok": true, "gone": true})
	}
	if have[len(have)-1].name == s.snap {
		return fmt.Errorf("%s@%s is the newest copy here; it stays as the base for the next send", s.rel, s.snap)
	}
	refs := "0"
	if s.FS == "zfs" {
		refs, _ = zfsGet(s.ds()+"@"+s.snap, "userrefs")
	}
	if refs != "0" || heldRe.MatchString(s.snap) {
		return fmt.Errorf("%s@%s is held here", s.rel, s.snap)
	}
	if err := s.delete(s.peer+"/"+s.rel, s.snap); err != nil {
		return err
	}
	return answer(object{"ok": true})
}
