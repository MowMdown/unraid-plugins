package main

import (
	"bytes"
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

// remotes.json. Each server logs in as root with its own key, which may only run serve (below),
// so it can only reach its own copies on the pools picked for it.

// Server is another server, named by its key.
type Server struct {
	Name string `json:"name"`
	Key  string `json:"key"`
	Host string `json:"host"` // "" for one that only sends here
	Port int    `json:"port"`
}

// SendTo is one this server replicates to. Offers is what it offered last: name => btrfs or zfs.
type SendTo struct {
	Name   string             `json:"name"`
	Host   string             `json:"host"`
	Port   int                `json:"port"`
	Offers orderedMap[string] `json:"pools"`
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

func (r *Remotes) findSendServer(serverName string) *SendTo {
	for i := range r.Send {
		if r.Send[i].Name == serverName {
			return &r.Send[i]
		}
	}
	return nil
}

func (r *Remotes) findAcceptedServer(serverName string) *AcceptFrom {
	for i := range r.Accept {
		if r.Accept[i].Name == serverName {
			return &r.Accept[i]
		}
	}
	return nil
}

func (r *Remotes) findServer(serverName string) *Server {
	for i := range r.Servers {
		if r.Servers[i].Name == serverName {
			return &r.Servers[i]
		}
	}
	return nil
}

var remotesFile = unraid.ConfigPath("remotes.json")

func readRemotes() *Remotes {
	raw, _ := os.ReadFile(remotesFile)
	return parseRemotes(raw)
}

func parseRemotes(raw []byte) *Remotes {
	var savedRemotes Remotes
	_ = json.Unmarshal(raw, &savedRemotes)
	remotes := &Remotes{append([]Server{}, savedRemotes.Servers...), []SendTo{}, []AcceptFrom{}}
	for _, sendServer := range savedRemotes.Send {
		if server := remotes.findServer(sendServer.Name); server != nil && server.Host != "" {
			remotes.Send = append(remotes.Send, SendTo{server.Name, server.Host, server.Port, sendServer.Offers})
		}
	}
	for _, acceptedServer := range savedRemotes.Accept {
		if server := remotes.findServer(acceptedServer.Name); server != nil {
			acceptedServer.Key = server.Key
			remotes.Accept = append(remotes.Accept, acceptedServer)
		}
	}
	return remotes
}

// changeRemotes runs change under a lock: a save and a server's offer both write the file.
func changeRemotes(changeList func(remotes *Remotes) error) error {
	lock, err := takeFileLock("remotes", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	return changeList(readRemotes())
}

func (r *Remotes) writeRemotes() error {
	if err := writeJSON(remotesFile, r); err != nil {
		return fmt.Errorf("Cannot save the remote servers: %w", err)
	}
	return nil
}

// saveOfferedPools keeps the pools a server offers, for the Replicate targets.
func saveOfferedPools(serverName string, offered orderedMap[string]) {
	_ = changeRemotes(func(remotes *Remotes) error {
		server := remotes.findSendServer(serverName)
		if server == nil || maps.Equal(server.Offers, offered) {
			return nil
		}
		server.Offers = offered
		return remotes.writeRemotes()
	})
}

// listRemoteTargets lists the pools on remote servers for Replicate: remote:<server>:<pool> => how it shows.
func (r *Remotes) listRemoteTargets(fs string) orderedMap[string] {
	targets := orderedMap[string]{}
	for _, server := range r.Send {
		for pool, kind := range server.Offers {
			if kind == fs {
				targets["remote:"+server.Name+":"+pool] = server.Name + ":" + unraid.DriveName(pool)
			}
		}
	}
	return targets
}

// ---- Saving what the Remote tab sends ----

var (
	serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	hostPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`)
	// from= in authorized_keys: hosts, IPs, CIDRs, * and ?, ! to exclude.
	fromPattern = regexp.MustCompile(`^(!?[A-Za-z0-9.:*?/-]+(,!?[A-Za-z0-9.:*?/-]+)*)?$`)
)

// saveServerTab saves the lists, then rewrites authorized_keys. Send and accept go by rows of the
// server list, as the names may just have changed.
func saveServerTab(req *request) (any, error) {
	var servers []Server
	var sendRows []int
	var accept []acceptRow
	if err := req.readFields("servers", &servers, "send", &sendRows, "accept", &accept); err != nil {
		return nil, err
	}
	if err := saveRemotes(servers, sendRows, accept, req.pools); err != nil {
		return nil, err
	}
	return struct {
		OK bool `json:"ok"`
		*Remotes
	}{true, readRemotes()}, nil
}

type acceptRow struct {
	Server int `json:"server"`
	AcceptFrom
}

func saveRemotes(servers []Server, sendRows []int, acceptRows []acceptRow, pools []Pool) error {
	return changeRemotes(func(oldRemotes *Remotes) error {
		remotes := &Remotes{}
		localName, err := localPublicKey()
		if err == nil {
			err = remotes.checkServers(servers, oldRemotes, parsePublicKey(localName))
		}
		if err == nil {
			err = remotes.checkSendList(sendRows, oldRemotes)
		}
		if err == nil {
			err = remotes.checkAcceptList(acceptRows, oldRemotes, pools)
		}
		if err == nil {
			err = remotes.writeRemotes()
		}
		if err != nil {
			return err
		}
		// A server taken away, or now at another address: its host key goes.
		for _, oldServer := range oldRemotes.Servers {
			if newServer := remotes.findServer(oldServer.Name); oldServer.Host != "" && (newServer == nil || newServer.Host != oldServer.Host || newServer.Port != oldServer.Port) {
				forgetHostKey(oldServer)
			}
		}
		// No longer sent to: its holds on the last autosnaps sent go too.
		for _, oldServer := range oldRemotes.Send {
			for _, pool := range pools {
				if remotes.findSendServer(oldServer.Name) == nil && pool.FS == "zfs" {
					zfsReleaseSent(pool.RootDataset, oldServer.Name)
				}
			}
		}
		if err := syncAuthorizedKeys(remotes.Accept); err != nil {
			return fmt.Errorf("Saved, but cannot update %s: %w", unraid.AuthorizedKeysPath(), err)
		}
		return nil
	})
}

// checkServers: each is named by the comment of its key, or keeps the name it had.
func (r *Remotes) checkServers(rows []Server, oldRemotes *Remotes, localName string) error {
	nameById, takenKeys := map[string]string{}, map[string]string{} // by key
	for _, server := range oldRemotes.Servers {
		if publicKey := parsePublicKey(server.Key); publicKey != "" {
			nameById[publicKey] = server.Name
		}
	}
	r.Servers = []Server{}
	for i, server := range rows {
		rowLabel, publicKey, serverName := fmt.Sprintf("Server %d", i+1), parsePublicKey(server.Key), nameFromKey(server.Key)
		if serverName == "" {
			serverName = nameById[publicKey]
		}
		server.Name, server.Key = serverName, publicKey
		switch {
		case publicKey == "":
			return fmt.Errorf("%s: the key is not an SSH public key (paste the whole line from the other server's Remote tab, ssh-ed25519 AAAA... snapshot-browser@name)", rowLabel)
		case publicKey == localName:
			return fmt.Errorf("%s: that is this server's own key. Paste the key shown on the other server's Remote tab", rowLabel)
		case takenKeys[publicKey] != "":
			return fmt.Errorf("%s: the same key as %s", rowLabel, takenKeys[publicKey])
		case serverName == "":
			return fmt.Errorf("%s: the key has no name at its end (snapshot-browser@name): paste the whole line", rowLabel)
		case !serverNamePattern.MatchString(serverName):
			return fmt.Errorf("%s: cannot name a server %s (letters, digits, - and _)", rowLabel, serverName)
		case r.findServer(serverName) != nil:
			return fmt.Errorf("Two servers are named %s: each server's key must end in its own name", serverName)
		case server.Host != "" && !hostPattern.MatchString(server.Host):
			return fmt.Errorf("Bad host for %s: %s", serverName, server.Host)
		case server.Port < 1 || server.Port > 65535:
			return fmt.Errorf("Bad SSH port for %s", serverName)
		}
		takenKeys[publicKey] = serverName
		r.Servers = append(r.Servers, server)
	}
	return nil
}

func (r *Remotes) checkSendList(rows []int, oldRemotes *Remotes) error {
	r.Send = []SendTo{}
	for _, i := range rows {
		if i < 0 || i >= len(r.Servers) {
			return errNoServer
		}
		server := r.Servers[i]
		if server.Host == "" {
			return fmt.Errorf("Give %s a host to send to it", server.Name)
		}
		// What it offers stays known until the next login says otherwise.
		sendServer := SendTo{server.Name, server.Host, server.Port, nil}
		if oldServer := oldRemotes.findSendServer(server.Name); oldServer != nil {
			sendServer.Offers = oldServer.Offers
		}
		r.Send = append(r.Send, sendServer)
	}
	return nil
}

func (r *Remotes) checkAcceptList(rows []acceptRow, oldRemotes *Remotes, pools []Pool) error {
	r.Accept = []AcceptFrom{}
	for _, row := range rows {
		if row.Server < 0 || row.Server >= len(r.Servers) {
			return errNoServer
		}
		server, acceptedServer := r.Servers[row.Server], row.AcceptFrom
		acceptedServer.Name, acceptedServer.Key, acceptedServer.From = server.Name, server.Key, strings.Join(strings.Fields(acceptedServer.From), "")
		if len(acceptedServer.Pools) == 0 {
			if !acceptedServer.Enabled {
				continue
			}
			return fmt.Errorf("Pick at least one pool or disk for %s to receive on", server.Name)
		}
		for _, poolId := range acceptedServer.Pools {
			// Not mounted right now is fine for one saved before (an unplugged drive).
			oldServer := oldRemotes.findAcceptedServer(server.Name)
			if _, ok := findPool(pools, poolId); !ok && (oldServer == nil || !slices.Contains(oldServer.Pools, poolId)) {
				return fmt.Errorf("%s is not a btrfs or zfs pool or disk here", poolId)
			}
		}
		if !fromPattern.MatchString(acceptedServer.From) {
			return fmt.Errorf("Bad host list for %s: %s (hosts or IPs, comma separated; * and CIDR allowed)", server.Name, acceptedServer.From)
		}
		r.Accept = append(r.Accept, acceptedServer)
	}
	return nil
}

var errNoServer = errors.New("No such remote server")

const (
	// protocol is what serve speaks; both servers must have the same.
	protocolVersion = 4
	otherVersion    = "runs a different version of the plugin; update both"
)

var (
	sshKey     = unraid.ConfigPath("ssh/id_ed25519")
	knownHosts = unraid.ConfigPath("ssh/known_hosts")
	// One login per server is shared for 10 minutes. The socket is our own: a shell opened by hand
	// must never go over a login that can only run serve.
	sharedLogin = "ControlPath=" + unraid.RuntimePath("ssh-%C")
)

// ---- Keys ----

// localPublicKey is this server's public key, made on first use.
func localPublicKey() (string, error) {
	if _, err := os.Stat(sshKey); err != nil {
		if err := os.MkdirAll(filepath.Dir(sshKey), 0o700); err != nil {
			return "", err
		}
		host, _ := os.Hostname()
		if _, err := runCommand("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "snapshot-browser@"+host, "-f", sshKey); err != nil {
			return "", fmt.Errorf("ssh-keygen: %w", err)
		}
	}
	raw, err := os.ReadFile(sshKey + ".pub")
	return strings.TrimSpace(string(raw)), err
}

var (
	keyTypes = []string{"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		"sk-ssh-ed25519@openssh.com"}
	keyPattern     = regexp.MustCompile(`^[A-Za-z0-9+/]{60,}={0,3}$`)
	notNamePattern = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	spacePattern   = regexp.MustCompile(`\s+`)
)

// parsePublicKey checks a pasted public key, "" when it is none. Comment and options are dropped.
func parsePublicKey(pasted string) string {
	fields := strings.Fields(pasted)
	if len(fields) < 2 || !slices.Contains(keyTypes, fields[0]) || !keyPattern.MatchString(fields[1]) {
		return ""
	}
	return fields[0] + " " + fields[1]
}

// nameFromKey is the name in a pasted key's comment: after the last @, up to the first dot.
func nameFromKey(pasted string) string {
	fields := spacePattern.Split(strings.TrimSpace(pasted), 3)
	if len(fields) < 3 {
		return ""
	}
	serverName := fields[2][strings.LastIndex(fields[2], "@")+1:]
	serverName, _, _ = strings.Cut(serverName, ".")
	serverName = strings.TrimLeft(notNamePattern.ReplaceAllString(serverName, "-"), "-_")
	return serverName[:min(len(serverName), 32)]
}

var (
	// A line of ours ends in snapshot-browser@<server> (older versions: with a :).
	ownKeyPattern = regexp.MustCompile(` snapshot-browser[@:]\S+$`)
	// Legacy: the lines older versions put around ours.
	oldBlockPattern = regexp.MustCompile(`^# (BEGIN|END) snapshot-browser paired servers`)
)

// syncAuthorizedKeys rewrites our lines in root's authorized_keys; all others are kept.
func syncAuthorizedKeys(accept []AcceptFrom) error {
	filePath := unraid.AuthorizedKeysPath()
	oldText, err := os.ReadFile(filePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	newText := replaceKeyLines(string(oldText), accept)
	if newText == string(oldText) {
		return nil
	}
	// Through a link to the real file (the flash drive), so the keys outlive a reboot.
	if realPath, err := filepath.EvalSymlinks(filePath); err == nil {
		filePath = realPath
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return err
	}
	tempPath := filePath + ".sb.tmp"
	if err := os.WriteFile(tempPath, []byte(newText), 0o600); err != nil {
		return err
	}
	return os.Rename(tempPath, filePath)
}

func replaceKeyLines(oldText string, accept []AcceptFrom) string {
	keyLines := []string{}
	for _, line := range splitLines(oldText) {
		if line = strings.TrimSuffix(line, "\r"); line != "" && !ownKeyPattern.MatchString(line) && !oldBlockPattern.MatchString(line) {
			keyLines = append(keyLines, line)
		}
	}
	for _, acceptedServer := range accept {
		if line := acceptedServer.authorizedKeyLine(); line != "" {
			keyLines = append(keyLines, line)
		}
	}
	if len(keyLines) == 0 {
		return ""
	}
	return strings.Join(keyLines, "\n") + "\n"
}

// authorizedKeyLine lets a key run serve as that server and nothing else. "" when off or not in order.
func (a AcceptFrom) authorizedKeyLine() string {
	publicKey := parsePublicKey(a.Key)
	if !a.Enabled || publicKey == "" || !serverNamePattern.MatchString(a.Name) {
		return ""
	}
	options := ""
	if a.From != "" {
		if !fromPattern.MatchString(a.From) {
			return "" // never without the limit that was asked for
		}
		options = `,from="` + a.From + `"`
	}
	return fmt.Sprintf(`command="%s serve %s",restrict%s %s snapshot-browser@%s`, unraid.EnginePath(), a.Name, options, publicKey, a.Name)
}

// ---- Requests ----

// sshCommand is the command line that has a server do a request, with waitSeconds to log in.
// Each argument is URL-encoded, as serve splits them on spaces.
func (s *SendTo) sshCommand(waitSeconds int, request ...string) []string {
	commandLine := []string{"ssh", "-T", "-i", sshKey, "-p", strconv.Itoa(s.Port)}
	for _, option := range []string{"BatchMode=yes", "IdentitiesOnly=yes", "LogLevel=ERROR", "StrictHostKeyChecking=accept-new",
		"UserKnownHostsFile=" + knownHosts, "ConnectTimeout=" + strconv.Itoa(waitSeconds), "ServerAliveInterval=30", "ServerAliveCountMax=4",
		"ControlMaster=auto", "ControlPersist=10m", sharedLogin} {
		commandLine = append(commandLine, "-o", option)
	}
	words := []string{}
	for _, argument := range request {
		words = append(words, url.PathEscape(argument))
	}
	return append(commandLine, "root@"+s.Host, strings.Join(words, " "))
}

const loginWaitSeconds = 15 // seconds

// askRemote has a server do a request that answers in JSON.
func (s *SendTo) askRemote(answer any, request ...string) error {
	return s.askRemoteWithin(loginWaitSeconds, answer, request...)
}

func (s *SendTo) askRemoteWithin(waitSeconds int, answer any, request ...string) error {
	if _, err := localPublicKey(); err != nil {
		return err
	}
	command := longCommand(s.sshCommand(waitSeconds, request...)...)
	// The shared login goes on in the background and may keep stderr open.
	command.WaitDelay = time.Second
	output, err := commandOutput(command)
	if err != nil {
		return s.explainSshError(err)
	}
	if err := json.Unmarshal([]byte(output), answer); err != nil {
		return fmt.Errorf("%s gave no answer: %w", s.Name, err)
	}
	return nil
}

var (
	otherHostPattern  = regexp.MustCompile(`REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed`)
	refusedPattern    = regexp.MustCompile(`Permission denied|publickey`)
	poolPrefixPattern = regexp.MustCompile(`(?m)^snapshot-browser: `)
)

// explainSshError gives the reason the other end gave, or what to do about a refused login.
func (s *SendTo) explainSshError(err error) error {
	reason := strings.TrimSpace(poolPrefixPattern.ReplaceAllString(err.Error(), ""))
	const serverHint = "Remote > Remote Servers"
	switch {
	case otherHostPattern.MatchString(reason):
		return fmt.Errorf("%s answers with a different SSH host key than when this server first logged in. If it was reinstalled, remove it under %s, Apply, then add it again", s.Host, serverHint)
	case refusedPattern.MatchString(reason):
		return fmt.Errorf("%s does not accept this server's key yet: add it under %s on %s and tick it under Accept from there (%s)", s.Host, serverHint, s.Host, reason)
	case strings.HasPrefix(reason, "ssh "): // nothing but the command and its exit code
		return errors.New("the connection was lost")
	}
	return errors.New(reason)
}

// serverInfo is what a server says of itself: the pools it offers this one.
type serverInfo struct {
	Protocol int                     `json:"protocol"`
	You      string                  `json:"you"`
	Host     string                  `json:"host"`
	Pools    orderedMap[offeredPool] `json:"pools"`
}

type offeredPool struct {
	FS   string  `json:"fs"`
	Free float64 `json:"free"` // bytes, 0 when not known
}

// fetchRemoteInfo asks for it. The pools become the Replicate targets there.
func (s *SendTo) fetchRemoteInfo(waitSeconds int) (*serverInfo, error) {
	var info serverInfo
	if err := s.askRemoteWithin(waitSeconds, &info, "info"); err != nil {
		return nil, err
	}
	if info.Protocol != protocolVersion {
		return nil, fmt.Errorf("%s %s", s.Name, otherVersion)
	}
	s.Offers = orderedMap[string]{}
	for pool, offered := range info.Pools {
		s.Offers[pool] = offered.FS
	}
	saveOfferedPools(s.Name, s.Offers)
	return &info, nil
}

// forgetHostKey drops a server's known host key and its login, for a new address or a reinstall.
func forgetHostKey(server Server) {
	_, _ = runCommand("ssh", "-O", "exit", "-o", sharedLogin, "-p", strconv.Itoa(server.Port), "root@"+server.Host)
	host := server.Host
	if server.Port != 22 {
		host = fmt.Sprintf("[%s]:%d", server.Host, server.Port)
	}
	if _, err := os.Stat(knownHosts); err == nil {
		_, _ = runCommand("ssh-keygen", "-R", host, "-f", knownHosts)
		_ = os.Remove(knownHosts + ".old")
	}
}

// closeLogins closes the logins still open, once nothing uses them.
func closeLogins() {
	sockets, _ := filepath.Glob(unraid.RuntimePath("ssh-*"))
	for _, socketPath := range sockets {
		_, _ = runCommand("ssh", "-O", "exit", "-o", "ControlPath="+socketPath, "any")
		_ = os.Remove(socketPath)
	}
}

// ---- Sending ----

// remoteTarget is a pool on a remote server as the target of a replication.
type remoteTarget struct {
	*SendTo
	remotePool string

	freeSpace  int64
	isSetAside bool // zfs: the next one is a full copy, to take the place of the one there
}

func (t *remoteTarget) targetName() string { return t.Name + "/" + t.remotePool }

var remoteSentFile = unraid.RuntimePath("remote-sent")

func (t *remoteTarget) openTarget(run *replicationRun) ([]knownSnapshot, error) {
	info, err := t.fetchRemoteInfo(loginWaitSeconds)
	if err != nil {
		return nil, err
	}
	switch kind := t.Offers[t.remotePool]; kind {
	case run.srcPool.FS:
	case "":
		return nil, fmt.Errorf("%s does not offer %s to this server (or it is not mounted there)", t.Name, unraid.MountPath(t.remotePool))
	default:
		return nil, fmt.Errorf("%s on %s is %s, not %s", unraid.MountPath(t.remotePool), t.Name, kind, run.srcPool.FS)
	}
	t.freeSpace = int64(info.Pools[t.remotePool].Free)
	if run.srcPool.FS == "zfs" {
		if err := run.zfsEnableRaw(); err != nil {
			return nil, err
		}
	}
	return t.listRemoteCopies(t.remotePool, run.relPath)
}

func (t *remoteTarget) closeTarget() {}

func (t *remoteTarget) freeBytes() int64 { return t.freeSpace }

// checkNewestGone: the server keeps the old copy beside the full one, renamed.
func (t *remoteTarget) checkNewestGone(run *replicationRun, newestName string) error {
	run.printLine("The newest snapshot on %s, %s, is gone here, so changes can't be added to that copy: sending a full one", t.targetName(), newestName)
	t.isSetAside = true
	return nil
}

// listRemoteCopies asks for the copies of relPath there, oldest first, by the id each was sent from.
func (s *SendTo) listRemoteCopies(pool, relPath string) ([]knownSnapshot, error) {
	var answer inventoryCopy
	if err := s.askRemote(&answer, "list", pool, relPath); err != nil {
		return nil, err
	}
	if answer.IDs == nil {
		return nil, fmt.Errorf("%s %s", s.Name, otherVersion)
	}
	return answer.IDs, nil
}

func (t *remoteTarget) receiveSnapshot(run *replicationRun, sendCommand []string, snapshotName string) error {
	request := []string{"recv", t.remotePool, run.relPath, snapshotName, run.srcPool.FS, "-", run.srcName()}
	if run.targetBaseName != "" {
		request[5] = run.targetBaseName
	}
	if t.isSetAside {
		request = append(request, "aside")
	}
	transferred, finishTransfer := showTransferProgress(t.Name, run.srcName(), true)
	received, err := t.sendStream(sendCommand, request, transferred)
	finishTransfer(err)
	if err != nil {
		return fmt.Errorf("send of %s: %w", snapshotName, err)
	}
	// The pages ask that server again, also when the answer to the commit is lost.
	touchFile(remoteSentFile)
	var reply struct {
		Aside string `json:"aside"`
	}
	if err := t.askRemote(&reply, "commit", t.remotePool, run.relPath, snapshotName, strconv.FormatInt(received.Size, 10), received.SHA256); err != nil {
		return fmt.Errorf("send of %s: %w", snapshotName, err)
	}
	touchFile(remoteSentFile)
	run.printLine("  received %s on %s (%s)", btrfsUnbasedName(snapshotName), t.targetName(), formatSize(received.Size))
	if reply.Aside != "" {
		run.printLine("  the old copy is kept on %s as %s", t.Name, reply.Aside)
	}
	t.isSetAside = false
	if run.srcPool.FS == "zfs" && !run.noHold && strings.HasPrefix(snapshotName, "autosnap_") {
		if err := zfsMoveHold(run.srcPath(), snapshotName, "snapshot-browser:"+t.targetName()); err != nil {
			run.printLine("Could not hold %s: %v", snapshotName, err)
		}
	}
	return nil
}

// receivedData is what the other end says it got.
type receivedData struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// sendStream sends a command's output as the input of a request, and checks that all of it arrived.
func (t *remoteTarget) sendStream(sendCommand, request []string, transferred io.Writer) (received receivedData, err error) {
	sendProcess, remoteProcess := longCommand(sendCommand...), longCommand(t.sshCommand(loginWaitSeconds, request...)...)
	output, err := sendProcess.StdoutPipe()
	if err != nil {
		return received, err
	}
	input, err := remoteProcess.StdinPipe()
	if err != nil {
		return received, err
	}
	var answer bytes.Buffer
	remoteProcess.Stdout = &answer
	waitRemote, err := startCommand(remoteProcess)
	if err != nil {
		return received, err
	}
	waitSend, err := startCommand(sendProcess)
	if err != nil {
		_ = input.Close()
		_ = waitRemote()
		return received, err
	}
	checksum := sha256.New()
	byteCount, copyErr := io.CopyBuffer(io.MultiWriter(input, checksum, transferred), output, make([]byte, 1<<20))
	_ = output.Close() // ends the send when the server broke off
	sendErr := waitSend()
	_ = input.Close()
	if err := waitRemote(); err != nil && (copyErr != nil || sendErr == nil) {
		return received, fmt.Errorf("%s could not receive it: %w", t.Name, t.explainSshError(err))
	}
	if sendErr != nil {
		return received, sendErr
	}
	if json.Unmarshal(answer.Bytes(), &received) != nil || received.Size != byteCount || received.SHA256 != hex.EncodeToString(checksum.Sum(nil)) {
		return received, errors.New("it did not arrive whole")
	}
	return received, nil
}

func touchFile(filePath string) {
	currentTime := time.Now()
	if os.Chtimes(filePath, currentTime, currentTime) != nil {
		_ = os.WriteFile(filePath, nil, 0o644)
	}
}

// ---- Bases ----

// The base for the next send is the newest copy both have, by comparing ids, never by name.

// snapshotPair is a snapshot both ends have, by its name on each.
type snapshotPair struct{ localName, remoteName string }

// matchRemoteSnapshots lists the snapshots here that a server has too, as they arrived: the last is the
// base. A btrfs one received here can be known there by its source's uuid.
func matchRemoteSnapshots(snapshots Snapshots, remoteSnapshots []knownSnapshot) []snapshotPair {
	nameById := map[string]string{} // id => name here
	for _, snapshot := range snapshots {
		for _, snapshotId := range snapshot.IDs {
			nameById[snapshotId] = snapshot.Name
		}
	}
	pairs := []snapshotPair{}
	for _, known := range remoteSnapshots {
		if localName, ok := nameById[known.ids[0]]; ok {
			pairs = slices.DeleteFunc(pairs, func(pair snapshotPair) bool { return pair.localName == localName })
			pairs = append(pairs, snapshotPair{localName, known.name})
		}
	}
	return pairs
}

// remoteCopies is what the servers sent to have of this one's snapshots.
type copiesOnServers struct {
	Asked     int64          `json:"asked"`
	Send      []SendTo       `json:"send"` // the servers asked
	Copies    []copiedItem   `json:"copies"`
	Unknown   []silentServer `json:"unknown"`
	askedTime time.Time
}

// copiedItem: the copies of <pool>/<rel> on <server>/<its pool>, snapshot => id.
type copiedItem struct {
	Of  string  `json:"of"`
	On  string  `json:"on"`
	IDs copyIDs `json:"ids"`
}

// silentServer is a server that did not answer, or not for every pool.
type silentServer struct {
	Name  string   `json:"name"`
	Why   string   `json:"why"`
	Kinds []string `json:"kinds"` // of its pools
}

// inventory is a server's answer: pool => what it holds. Missing: offered, but not mounted now.
type inventory struct {
	Protocol int                       `json:"protocol"`
	Pools    orderedMap[inventoryPool] `json:"pools"`
	Missing  []string                  `json:"missing"`
}

type inventoryPool struct {
	FS     string                    `json:"fs"`
	Copies orderedMap[inventoryCopy] `json:"copies"` // rel => its copies
}

type inventoryCopy struct {
	From  string   `json:"from,omitempty"`
	Snaps []string `json:"snaps"`
	IDs   copyIDs  `json:"ids"`
}

// copyIDs are the copies of one, oldest first. In JSON: snapshot => the id it was sent from.
type copyIDs []knownSnapshot

func (c copyIDs) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(c, func(known knownSnapshot) (string, any) { return known.name, known.ids[0] })
}

func (c *copyIDs) UnmarshalJSON(raw []byte) error {
	*c = copyIDs{}
	return readOrderedJSON(raw, func(snapshotName, snapshotId string) {
		*c = append(*c, knownSnapshot{snapshotName, []string{snapshotId}})
	})
}

var (
	remoteCopiesFile = unraid.RuntimePath("remote-copies.json")
	lastRemoteCopies *copiesOnServers // by this run
)

// fetchRemoteCopies asks each server sent to, at most once a minute. reason (refresh or prune) is for the
// syslog there.
func fetchRemoteCopies(reason string) *copiesOnServers {
	if lastRemoteCopies != nil && time.Since(lastRemoteCopies.askedTime) < time.Minute {
		return lastRemoteCopies
	}
	answer := &copiesOnServers{Asked: time.Now().Unix(), Send: readRemotes().Send, Copies: []copiedItem{}, Unknown: []silentServer{}}
	for _, server := range answer.Send {
		// Never offered a pool (not tested yet): nothing was sent there.
		if len(server.Offers) == 0 {
			continue
		}
		var inventory inventory
		err := server.askRemoteWithin(5, &inventory, "inventory", reason)
		silent := silentServer{Name: server.Name}
		switch {
		case err != nil:
			silent.Why = err.Error()
		case inventory.Protocol != protocolVersion:
			silent.Why = "it " + otherVersion
		case len(inventory.Missing) > 0:
			silent.Why, silent.Kinds = strings.Join(inventory.Missing, ", ")+" is not mounted there", []string{"btrfs", "zfs"}
		}
		if silent.Why != "" {
			if silent.Kinds == nil {
				silent.Kinds = slices.Collect(maps.Values(server.Offers))
			}
			answer.Unknown = append(answer.Unknown, silent)
		}
		if err == nil && inventory.Protocol == protocolVersion {
			for pool, poolCopies := range inventory.Pools {
				for _, copy := range poolCopies.Copies {
					answer.Copies = append(answer.Copies, copiedItem{copy.From, server.Name + "/" + pool, copy.IDs})
				}
			}
		}
	}
	answer.askedTime = time.Now()
	if len(answer.Unknown) == 0 {
		_ = writeJSON(remoteCopiesFile, answer)
	}
	lastRemoteCopies = answer
	return answer
}

func forgetRemoteCopies() { lastRemoteCopies = nil }

// readRemoteCopies is the last whole answer, however old. nil once something was sent since, or the
// servers have changed.
func readRemoteCopies() *copiesOnServers {
	raw, err := os.ReadFile(remoteCopiesFile)
	var saved copiesOnServers
	if err != nil || json.Unmarshal(raw, &saved) != nil || !reflect.DeepEqual(saved.Send, readRemotes().Send) {
		return nil
	}
	if info, err := os.Stat(remoteSentFile); err == nil && saved.Asked <= info.ModTime().Unix() {
		return nil
	}
	return &saved
}

// markRemoteBases marks the replication bases on remote servers among a pool's items.
func (c *copiesOnServers) markRemoteBases(items Items, pool Pool) {
	for _, copied := range c.Copies {
		relPath, ok := strings.CutPrefix(copied.Of, pool.ID+"/")
		item := items.findItem(relPath)
		if !ok || item == nil {
			continue
		}
		pairs := matchRemoteSnapshots(item.Snaps, copied.IDs)
		if len(pairs) == 0 {
			continue
		}
		for i := range item.Snaps {
			if snapshot := &item.Snaps[i]; snapshot.Name == pairs[len(pairs)-1].localName {
				snapshot.Base, snapshot.remotePools = append(snapshot.Base, copied.On), append(snapshot.remotePools, copied.On)
			}
		}
	}
}

// hasPool says whether anything of a pool was sent anywhere.
func (c *copiesOnServers) hasPool(pool Pool) bool {
	return slices.ContainsFunc(c.Copies, func(copied copiedItem) bool { return strings.HasPrefix(copied.Of, pool.ID+"/") })
}

type basesAnswer struct {
	// Pool => rel => snapshot => the pools on servers that build on it.
	Bases   map[string]map[string]map[string][]string `json:"bases"`
	Unknown map[string]string                         `json:"unknown"` // server => why it could not be asked
}

// listRemoteBases is fetched after the tables, so a server that is off never holds those up.
func listRemoteBases(isRefresh bool) basesAnswer {
	bases := basesAnswer{map[string]map[string]map[string][]string{}, map[string]string{}}
	var copies *copiesOnServers
	if !isRefresh {
		copies = readRemoteCopies()
	}
	if copies == nil {
		copies = fetchRemoteCopies("refresh")
	}
	for _, pool := range listPools() {
		for _, silent := range copies.Unknown {
			if slices.Contains(silent.Kinds, pool.FS) {
				bases.Unknown[silent.Name] = silent.Why
			}
		}
		if !copies.hasPool(pool) {
			continue
		}
		items, err := pool.listItems()
		if err != nil {
			continue
		}
		copies.markRemoteBases(items, pool)
		for _, item := range items {
			for _, snapshot := range item.Snaps {
				if len(snapshot.remotePools) == 0 {
					continue
				}
				if bases.Bases[pool.ID] == nil {
					bases.Bases[pool.ID] = map[string]map[string][]string{}
				}
				if bases.Bases[pool.ID][item.Rel] == nil {
					bases.Bases[pool.ID][item.Rel] = map[string][]string{}
				}
				bases.Bases[pool.ID][item.Rel][snapshot.Name] = snapshot.remotePools
			}
		}
	}
	return bases
}

// ---- Fetching back ----

// A copy comes back as .snapshots/<rel> on btrfs, as a dataset <rel>_<snapshot> on zfs, always in
// full: an incremental one would tie it to the live one.

// fetchCopy brings a snapshot back from a pool on the server, and says where it is.
func (s *SendTo) fetchCopy(remotePool, relPath, snapshotName string, targetPool Pool, printLine func(string, ...any)) (string, error) {
	printLine("Restoring %s@%s from %s to %s", relPath, snapshotName, s.Name, targetPool.ID)
	remoteSnapshots, err := s.listRemoteCopies(remotePool, relPath)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(remoteSnapshots, func(known knownSnapshot) bool { return known.name == snapshotName })
	if i < 0 {
		return "", fmt.Errorf("%s has no copy %s@%s", s.Name, relPath, snapshotName)
	}
	request := []string{"get", remotePool, relPath, snapshotName}
	if targetPool.FS == "zfs" {
		return s.zfsFetchCopy(request, relPath, snapshotName, targetPool, printLine)
	}
	return s.btrfsFetchCopy(request, remoteSnapshots[:i+1], relPath, snapshotName, targetPool, printLine)
}

func (s *SendTo) notReceivedError(snapshotName string, err error) error {
	if stopContext.Err() != nil {
		return errors.New("stopped before it finished; nothing was left half done")
	}
	return fmt.Errorf("receiving %s: %w", snapshotName, s.explainSshError(err))
}

// ---- The Remote tab's popup ----

// showRemoteCopies is what a server keeps for this one, and the pools here each could come back to.
func showRemoteCopies(req *request) (any, error) {
	server := readRemotes().findSendServer(req.Get("server"))
	if server == nil {
		return nil, errNoServer
	}
	var inventory inventory
	if err := server.askRemote(&inventory, "inventory", "restore"); err != nil {
		return nil, err
	}
	poolsByKind := map[string][]string{}
	for _, pool := range req.pools {
		poolsByKind[pool.FS] = append(poolsByKind[pool.FS], pool.ID)
	}
	// Bases: <pool>/<rel> => its pool there => the newest copy its source still has.
	// Live: pool => which of the copies are live here.
	basesByItem, liveCopies, itemsByPool := map[string]map[string]string{}, map[string][]string{}, map[string]Items{}
	for remotePool, poolCopies := range inventory.Pools {
		for _, pool := range req.pools {
			if pool.FS != poolCopies.FS {
				continue
			}
			if liveCopies[pool.ID] == nil {
				itemsByPool[pool.ID], _ = pool.listItems()
				liveCopies[pool.ID] = []string{}
			}
			for relPath, copy := range poolCopies.Copies {
				if itemsByPool[pool.ID].findItem(relPath).isLive() && !slices.Contains(liveCopies[pool.ID], relPath) {
					liveCopies[pool.ID] = append(liveCopies[pool.ID], relPath)
				}
				srcRelPath, ok := strings.CutPrefix(copy.From, pool.ID+"/")
				item := itemsByPool[pool.ID].findItem(srcRelPath)
				if !ok || item == nil {
					continue
				}
				if pairs := matchRemoteSnapshots(item.Snaps, copy.IDs); len(pairs) > 0 {
					if basesByItem[copy.From] == nil {
						basesByItem[copy.From] = map[string]string{}
					}
					basesByItem[copy.From][remotePool] = pairs[len(pairs)-1].remoteName
				}
			}
		}
	}
	return jsonObject{"there": inventory.Pools, "pools": poolsByKind, "bases": basesByItem, "live": liveCopies}, nil
}

// isLive: a subvolume or dataset of the pool's own, not only copies of one.
func (it *Item) isLive() bool { return it != nil && !it.Orphan && !it.Recv }

// restoreRemoteCopy fetches a copy. action: keep (only the snapshot), next (a writable copy beside
// the live one) or restore (where there is none).
func restoreRemoteCopy(req *request) (any, error) {
	server := readRemotes().findSendServer(req.Get("server"))
	pool, relPath, snapshotName, action := req.Get("rpool"), req.Get("name"), req.Get("snap"), req.Get("action")
	targetPool, ok := findPool(req.pools, req.Get("target"))
	if action == "" {
		action = "keep"
	}
	switch {
	case server == nil:
		return nil, errNoServer
	case !relPathPattern.MatchString(relPath):
		return nil, errBadName
	case !poolNamePattern.MatchString(pool):
		return nil, errors.New("Bad pool")
	case !snapshotNamePattern.MatchString(snapshotName):
		return nil, errors.New("Bad snapshot name")
	case !ok:
		return nil, fmt.Errorf("%s is not a btrfs or zfs pool", req.Get("target"))
	case !slices.Contains([]string{"keep", "next", "restore"}, action):
		return nil, errors.New("Bad action")
	case unraid.IsStopping():
		return nil, errArrayStopping
	}
	items, err := targetPool.listItems()
	if err != nil {
		return nil, err
	}
	besidePath := strings.TrimPrefix(restoredCopyPath(targetPool.rootPath()+"/"+relPath, targetPool.rootPath(), true), targetPool.rootPath()+"/")
	switch isLive := items.findItem(relPath).isLive(); {
	case action == "restore" && (isLive || targetPool.FS == "zfs" && zfsExists(targetPool.datasetName(relPath))):
		return nil, fmt.Errorf("%s already exists on %s", relPath, targetPool.ID)
	case action == "restore" && targetPool.FS == "btrfs" && fileExists(targetPool.rootPath()+"/"+relPath):
		return nil, fmt.Errorf("%s already exists", targetPool.rootPath()+"/"+relPath)
	case action == "next" && !isLive:
		return nil, fmt.Errorf("%s is not on %s", relPath, targetPool.ID)
	case action == "next" && (items.findItem(besidePath) != nil || fileExists(targetPool.rootPath()+"/"+besidePath)):
		return nil, fmt.Errorf("%s already exists on %s", besidePath, targetPool.ID)
	}
	if !req.isTask {
		return req.startTask("server", "rpool", "name", "snap", "target", "action"), nil
	}
	copyName, err := server.fetchCopy(pool, relPath, snapshotName, targetPool, req.printToTask)
	if err != nil {
		return nil, err
	}
	taskName := relPath + "@" + snapshotName + " from " + server.Name
	switch action {
	case "next":
		if err := targetPool.makeWritable(copyName, besidePath); err != nil {
			return nil, err
		}
		return messageReply("Restored %s next to it, as %s", taskName, besidePath), nil
	case "restore":
		if targetPool.FS == "btrfs" {
			if err := makeParentFolders(targetPool.rootPath(), relPath, ""); err != nil {
				return nil, err
			}
		}
		if err := targetPool.makeWritable(copyName, relPath); err != nil {
			return nil, err
		}
		return messageReply("Restored %s to %s", taskName, targetPool.ID), nil
	}
	return messageReply("Fetched %s", taskName), nil
}

func (p Pool) makeWritable(snapshotName, relPath string) error {
	if p.FS == "zfs" {
		_, err := runCommand("zfs", "clone", "-p", "-o", "readonly=off", "-o", "canmount=on", snapshotName, p.datasetName(relPath))
		return err
	}
	return btrfsCopySnapshot(snapshotName, p.rootPath()+"/"+relPath)
}

func showServers(req *request) (any, error) {
	key, err := localPublicKey()
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	offeredPools := orderedMap[string]{}
	for _, pool := range req.pools {
		offeredPools[pool.ID] = pool.FS
	}
	return struct {
		*Remotes
		Key   string             `json:"key"`
		Host  string             `json:"host"`
		Pools orderedMap[string] `json:"pools"`
	}{readRemotes(), key, host, offeredPools}, nil
}

// testServer checks the host, the port and that the other end accepts this server's key.
func testServer(req *request) (any, error) {
	server := readRemotes().findSendServer(req.Get("server"))
	if server == nil {
		return nil, errNoServer
	}
	info, err := server.fetchRemoteInfo(loginWaitSeconds)
	if err != nil {
		return nil, err
	}
	return struct {
		*Remotes
		OK   bool        `json:"ok"`
		Info *serverInfo `json:"info"`
	}{readRemotes(), true, info}, nil
}

// showRemoteTargets lists where Replicate can send to. A server that doesn't answer keeps its last offer.
func showRemoteTargets(req *request) (any, error) {
	for _, server := range readRemotes().Send {
		_, _ = server.fetchRemoteInfo(4)
	}
	return jsonObject{"targets": readRemotes().listRemoteTargets(req.Get("fs"))}, nil
}

// ======== The receiving end ========

// server answers a remote server: sshd runs only serve for its key. The README lists the
// requests; change them only together with protocol.
type copyServer struct {
	peerName       string
	acceptedServer *AcceptFrom
	pools          []Pool

	Pool                  // the one this request is for
	relPath, snapshotName string
	isStaged              bool // zfs: the copy worked on is at stageDataset()
}

func serveRequest(peerName, request string) error {
	if err := checkSavedSettings(); err != nil {
		return err
	}
	server := &copyServer{peerName: peerName, pools: listPools()}
	if server.acceptedServer = readRemotes().findAcceptedServer(peerName); server.acceptedServer == nil || !server.acceptedServer.Enabled || !serverNamePattern.MatchString(peerName) {
		return errors.New("this server is not accepting copies from you")
	}
	if unraid.IsStopping() {
		return errors.New("the array is stopping here; try again later")
	}
	arguments := []string{}
	for _, word := range strings.Fields(request) {
		argument, err := url.PathUnescape(word)
		if err != nil {
			return errors.New("bad request")
		}
		arguments = append(arguments, argument)
	}
	nextArgument := func() string {
		if len(arguments) == 0 {
			return ""
		}
		argument := arguments[0]
		arguments = arguments[1:]
		return argument
	}
	verb := nextArgument()
	switch verb {
	case "info":
		server.logRequest("check connection and pools")
		return sendReply(server.serverInfo())
	case "inventory":
		reason := map[string]string{"refresh": "refresh snapshots", "prune": "check snapshots before pruning there",
			"restore": "list snapshots to restore"}[nextArgument()]
		if reason == "" {
			reason = "list snapshots"
		}
		server.logRequest(reason)
		inventory, err := server.listInventory()
		if err != nil {
			return err
		}
		return sendReply(inventory)
	}
	// Everything else names the pool first, then the copy.
	if err := server.selectPool(nextArgument()); err != nil {
		return err
	}
	var err error
	if server.relPath, err = server.checkRelArgument(nextArgument()); err != nil {
		return err
	}
	if verb == "list" {
		server.logRequest("compare snapshots of " + server.relPath + " on " + server.ID)
		copies, err := server.listOwnCopies()
		if err != nil {
			return err
		}
		return sendReply(inventoryCopy{Snaps: copies.listNames(), IDs: copies})
	}
	if server.snapshotName, err = checkSnapshotArgument(nextArgument()); err != nil {
		return err
	}
	// A commit is the end of a recv, so not said.
	if requestText := map[string]string{"recv": "receive %s on %s", "get": "send back %s from %s", "delete": "prune %s on %s"}[verb]; requestText != "" {
		server.logRequest(fmt.Sprintf(requestText, server.relPath+"@"+server.snapshotName, server.ID))
	}
	switch verb {
	case "recv":
		return server.receiveCopy(nextArgument(), nextArgument(), nextArgument(), nextArgument())
	case "commit":
		return server.commitCopy(nextArgument() + " " + strings.ToLower(nextArgument()))
	case "get":
		return server.sendBack(nextArgument())
	case "delete":
		return server.pruneCopies()
	}
	return errors.New("unknown request")
}

func sendReply(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func (s *copyServer) logRequest(taskName string) { writeSyslog("%s: %s", s.peerName, taskName) }

// selectPool picks a pool offered to the sender. Not one unmounted: its folder would be in RAM.
func (s *copyServer) selectPool(poolId string) error {
	if !slices.Contains(s.acceptedServer.Pools, poolId) {
		return fmt.Errorf("%s is not offered to you here", poolId)
	}
	pool, ok := findPool(s.pools, poolId)
	if !ok {
		return fmt.Errorf("%s is not mounted here right now", poolId)
	}
	s.Pool = pool
	return nil
}

var snapshotNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$`)

func (s *copyServer) checkRelArgument(relPath string) (string, error) {
	if !relPathPattern.MatchString(relPath) {
		return "", errBadName
	}
	return relPath, nil
}

func checkSnapshotArgument(snapshotName string) (string, error) {
	if !snapshotNamePattern.MatchString(snapshotName) || len(snapshotName) > 200 {
		return "", errors.New("bad snapshot name")
	}
	return snapshotName, nil
}

// ---- What is here ----

func (s *copyServer) copyDataset() string { return s.RootDataset + "/" + s.peerName + "/" + s.relPath }
func (s *copyServer) copyFolder() string {
	return btrfsSnapshotPath(s.rootPath(), s.peerName+"/"+s.relPath)
}

// markPath is the file beside a btrfs copy until its commit, with "<size> <sha256>" once received.
func (s *copyServer) markPath() string { return btrfsMarkPath(s.copyFolder() + "/" + s.snapshotName) }

// stageDataset is where a zfs full copy is received that will take rel's place, a name no sender can use.
func (s *copyServer) stageDataset() string {
	return path.Dir(s.copyDataset()) + "/." + path.Base(s.copyDataset()) + ".receiving"
}

func (c copyIDs) listNames() []string {
	names := []string{}
	for _, known := range c {
		names = append(names, known.name)
	}
	return names
}

func (c copyIDs) hasSnapshot(snapshotName string) bool {
	return slices.ContainsFunc(c, func(known knownSnapshot) bool { return known.name == snapshotName })
}

// listReceived lists the sender's finished copies on the pool. A failed listing is an error, not
// "none": the sender prunes by this.
func (s *copyServer) listReceived() (map[string]copyIDs, error) {
	if s.FS == "zfs" {
		return s.zfsListReceived()
	}
	return s.btrfsListReceived()
}

// readSrc is the tag on the copies of rel here, "" when there is none.
func (s *copyServer) readSrc(relPath string) string {
	if s.FS == "btrfs" {
		return s.Pool.btrfsReadSrc(s.peerName + "/" + relPath)
	}
	holdTag, _ := zfsGetProperty(s.RootDataset+"/"+s.peerName+"/"+relPath, "snapshot-browser:from")
	return holdTag
}

// listOwnCopies lists the finished copies of rel, none when rel is something else here.
func (s *copyServer) listOwnCopies() (copyIDs, error) {
	if !strings.HasPrefix(s.readSrc(s.relPath), s.peerName+":") {
		return copyIDs{}, nil
	}
	copiesByPath, err := s.listReceived()
	return append(copyIDs{}, copiesByPath[s.relPath]...), err
}

// checkOwnCopies is listOwnCopies, for requests that make no sense for anything else.
func (s *copyServer) checkOwnCopies() (copyIDs, error) {
	if !strings.HasPrefix(s.readSrc(s.relPath), s.peerName+":") {
		return nil, fmt.Errorf("%s here did not come from you", s.relPath)
	}
	return s.listOwnCopies()
}

// isPathUsed says whether rel here holds something untagged: a share or this server's own snapshots.
func (s *copyServer) isPathUsed() bool {
	if s.FS == "zfs" {
		return zfsExists(s.copyDataset())
	}
	return fileExists(s.rootPath()+"/"+s.peerName+"/"+s.relPath) || s.btrfsHasCopies()
}

func (s *copyServer) hasCopies() bool {
	if s.FS == "zfs" {
		return zfsExists(s.copyDataset())
	}
	return s.btrfsHasCopies()
}

// listUncommitted lists the copies of rel that arrived but were never committed.
func (s *copyServer) listUncommitted() []string {
	if s.FS == "zfs" {
		return s.zfsListUncommitted()
	}
	return s.btrfsListUncommitted()
}

func (s *copyServer) dropCopy(snapshotName string) {
	switch {
	case s.isStaged:
		s.zfsDropStage()
	case s.FS == "zfs":
		s.zfsDropCopy(snapshotName)
	default:
		btrfsDropReceived(s.copyFolder() + "/" + snapshotName)
	}
}

// ---- Requests ----

func (s *copyServer) serverInfo() any {
	host, _ := os.Hostname()
	pools := orderedMap[offeredPool]{}
	for _, poolId := range s.acceptedServer.Pools {
		if pool, ok := findPool(s.pools, poolId); ok {
			pools[poolId] = offeredPool{pool.FS, float64(freeBytes(pool.rootPath()))}
		}
	}
	return serverInfo{protocolVersion, s.peerName, host, pools}
}

func (s *copyServer) listInventory() (any, error) {
	inventory := inventory{protocolVersion, orderedMap[inventoryPool]{}, []string{}}
	for _, poolId := range s.acceptedServer.Pools {
		if s.selectPool(poolId) != nil {
			inventory.Missing = append(inventory.Missing, poolId)
			continue
		}
		copiesByPath, err := s.listReceived()
		if err != nil {
			return nil, err
		}
		copies := orderedMap[inventoryCopy]{}
		for relPath, ids := range copiesByPath {
			if srcRelPath, ok := strings.CutPrefix(s.readSrc(relPath), s.peerName+":"); ok {
				copies[relPath] = inventoryCopy{srcRelPath, ids.listNames(), ids}
			}
		}
		if len(copies) > 0 {
			inventory.Pools[poolId] = inventoryPool{s.FS, copies}
		}
	}
	return inventory, nil
}

// receiveCopy takes a copy in. It counts only after a commit with the same size and sha256: a cut
// connection can look like a normal end of input here.
func (s *copyServer) receiveCopy(itemType, parentName, srcName, asideName string) error {
	if itemType != s.FS {
		return fmt.Errorf("%s here is %s; a %s copy cannot go there", s.ID, s.FS, itemType)
	}
	var err error
	if parentName == "-" {
		parentName = ""
	} else if parentName, err = checkSnapshotArgument(parentName); err != nil {
		return err
	}
	if srcName, err = s.checkRelArgument(srcName); err != nil {
		return err
	}
	srcName = s.peerName + ":" + srcName
	// Only into a rel that holds this very source's copies, or nothing yet.
	holdTag := s.readSrc(s.relPath)
	if holdTag != srcName && !s.hasCopies() {
		holdTag = "" // its last copy is gone
	}
	if holdTag != srcName && s.FS == "zfs" && zfsHasOnlyChildren(s.copyDataset()) {
		return fmt.Errorf(childrenOnlyOption, s.ID)
	}
	if holdTag != "" && holdTag != "-" && holdTag != srcName {
		return fmt.Errorf("%s on %s here holds copies of something else; send it to another pool there, or remove them on this server", s.relPath, s.ID)
	}
	if (holdTag == "" || holdTag == "-") && s.isPathUsed() {
		return fmt.Errorf("%s on %s here is in use by this server (a share or its snapshots); send it to another pool there", s.relPath, s.ID)
	}
	// A copy an earlier try left uncommitted: the sender never builds on one, so it goes.
	for _, snapshotName := range s.listUncommitted() {
		s.dropCopy(snapshotName)
	}
	if s.FS == "zfs" {
		s.zfsDropStage()
	}
	copiesByPath, err := s.listReceived()
	if err != nil {
		return err
	}
	copies, isReplacing := copiesByPath[s.relPath], s.FS == "zfs" && parentName == "" && asideName == "aside"
	if copies.hasSnapshot(btrfsUnbasedName(s.snapshotName)) && !isReplacing {
		return fmt.Errorf("%s@%s is already here", s.relPath, s.snapshotName)
	}
	if parentName != "" && !copies.hasSnapshot(parentName) {
		return fmt.Errorf("%s@%s is not here, so changes since it cannot be received", s.relPath, parentName)
	}
	var commandLine []string
	if s.FS == "zfs" {
		commandLine, err = s.zfsReceiveCommand(parentName, isReplacing)
	} else {
		btrfsCleanIncomplete(s.rootPath())
		// Held until this ends.
		var lock *os.File
		if lock, err = btrfsLockReceive(); err == nil {
			defer lock.Close()
			commandLine, err = s.btrfsReceiveCommand()
		}
	}
	if err != nil {
		return err
	}
	transferred, finishTransfer := showTransferProgress(s.peerName, poolItemName(s.ID, s.relPath), false)
	received, err := readStream(commandLine, transferred)
	finishTransfer(err)
	if err != nil {
		s.dropCopy(s.snapshotName)
		s.logLostReceive(err)
		if unraid.IsStopping() {
			return errors.New("its array is stopping")
		}
		return fmt.Errorf("receiving %s@%s failed: %w", s.relPath, s.snapshotName, err)
	}
	// From here a hang-up doesn't take the copy away: the next receive does.
	if err := s.markPending(fmt.Sprintf("%d %s", received.Size, received.SHA256), srcName); err != nil {
		s.dropCopy(s.snapshotName)
		return err
	}
	return sendReply(received)
}

// transfer is what footer.js shows of a copy coming in or going out. At is the time here, as a
// page also gets the last message sent before it was opened.
type transfer struct {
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

func (c *counter) Write(data []byte) (int, error) { c.Add(int64(len(data))); return len(data), nil }

const timerSeconds = 2 // seconds

// showTransferProgress tells the pages every 2 seconds how much was transferred, and finally how it ended.
func showTransferProgress(peerName, itemName string, isSentBack bool) (transferred *counter, result func(err error)) {
	transferred = &counter{}
	lastBytes := int64(0)
	return transferred, sendToFooter(func(result string) any {
		nowBytes, bytesPerSecond := transferred.Load(), int64(0)
		if result == "" {
			bytesPerSecond = (nowBytes - lastBytes) / timerSeconds
		}
		lastBytes = nowBytes
		return transfer{os.Getpid(), time.Now().Unix(), peerName, isSentBack, itemName, formatSize(nowBytes), formatSize(bytesPerSecond), result}
	})
}

// sendToFooter sends what say gives to the footer every 2 seconds, and at the end done: ok or failed.
func sendToFooter(makeMessage func(result string) any) (finish func(err error)) {
	sendMessage := func(result string) {
		raw, _ := json.Marshal(makeMessage(result))
		_ = unraid.PublishMessage("snapshot-browser-moving", string(raw))
	}
	stopSignal, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(timerSeconds * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopSignal:
				return
			case <-tick.C:
				sendMessage("")
			}
		}
	}()
	return func(err error) {
		close(stopSignal)
		<-stopped
		if err != nil {
			sendMessage("failed")
		} else {
			sendMessage("ok")
		}
	}
}

// maxSilence is how long nothing may arrive before the sender counts as gone, such as one that lost
// its power.
const maxSilence = 10 * time.Minute

var errQuiet = errors.New("nothing received for 10 minutes, dropped the unfinished copy")

// readStream feeds stdin to a command, until the sender is gone or the array stops.
func readStream(commandLine []string, transferred io.Writer) (receivedData, error) {
	command := longCommand(commandLine...)
	input, err := command.StdinPipe()
	if err != nil {
		return receivedData{}, err
	}
	waitCommand, err := startCommand(command)
	if err != nil {
		return receivedData{}, err
	}
	silence := time.NewTimer(maxSilence)
	defer silence.Stop()
	type result struct {
		receivedData
		err error
	}
	copyResult := make(chan result, 1)
	go func() {
		checksum := sha256.New()
		byteCount, err := io.CopyBuffer(io.MultiWriter(silenceTimer{silence}, input, checksum, transferred), os.Stdin, make([]byte, 1<<20))
		_ = input.Close()
		copyResult <- result{receivedData{byteCount, hex.EncodeToString(checksum.Sum(nil))}, err}
	}()
	select {
	case result := <-copyResult:
		if err := waitCommand(); err != nil {
			return result.receivedData, err
		}
		if result.Size == 0 {
			return result.receivedData, errors.New("nothing arrived")
		}
		return result.receivedData, result.err
	case <-stopContext.Done(): // a read that waits for the sender can't be broken off
		_ = waitCommand()
		return receivedData{}, errStopping
	case <-silence.C:
		_ = command.Process.Signal(syscall.SIGTERM)
		_ = waitCommand()
		return receivedData{}, errQuiet
	}
}

// silenceTimer starts the wait for the next data again when some arrives.
type silenceTimer struct{ timer *time.Timer }

func (h silenceTimer) Write(data []byte) (int, error) {
	h.timer.Reset(maxSilence)
	return len(data), nil
}

// markPending keeps a copy out of use until it is committed with sum, and tags it with its source.
func (s *copyServer) markPending(checksum, srcName string) error {
	if s.FS == "btrfs" {
		return s.btrfsMarkPending(checksum, srcName)
	}
	return s.zfsMarkPending(checksum, srcName)
}

// commitCopy keeps the copy if checksum is what arrived.
func (s *copyServer) commitCopy(checksum string) error {
	receivedSum := ""
	if s.FS == "zfs" {
		receivedSum = s.zfsReadPending()
	} else {
		raw, _ := os.ReadFile(s.markPath())
		receivedSum = strings.TrimSpace(string(raw))
	}
	// A copy already committed is not waiting: a repeated commit leaves it be.
	if receivedSum == "" {
		return fmt.Errorf("%s@%s is not waiting for a commit", s.relPath, s.snapshotName)
	}
	if receivedSum != checksum {
		s.dropCopy(s.snapshotName)
		err := errors.New("the copy did not arrive whole")
		s.logLostReceive(err)
		return err
	}
	if s.isStaged {
		old, err := s.zfsSwapStage()
		if err != nil {
			return err
		}
		s.logKeptCopy(receivedSum)
		return sendReply(jsonObject{"ok": true, "aside": old})
	}
	var err error
	if s.FS == "zfs" {
		_, err = runCommand("zfs", "inherit", "snapshot-browser:pending", s.copyDataset()+"@"+s.snapshotName)
	} else {
		err = btrfsKeepReceived(s.copyFolder() + "/" + s.snapshotName)
	}
	if err != nil {
		return err
	}
	s.logKeptCopy(receivedSum)
	return sendReply(jsonObject{"ok": true})
}

// logLostReceive and logKeptCopy say how a receive ended. Lost is only a warning: the sender alerts itself.
func (s *copyServer) logLostReceive(err error) {
	if stopContext.Err() != nil {
		err = errors.New("the sender stopped, or the connection was lost")
	}
	reportResult(unraid.Message{Key: s.failureKey(), What: "Receive Failed", End: unraid.Interrupted,
		More: fmt.Sprintf("%s@%s from %s to %s did not finish: %v", s.relPath, s.snapshotName, s.peerName, s.ID, err)})
}

// sum starts with the size.
func (s *copyServer) logKeptCopy(checksum string) {
	sizeText, _, _ := strings.Cut(checksum, " ")
	byteCount, _ := strconv.ParseInt(sizeText, 10, 64)
	reportResult(unraid.Message{Key: s.failureKey(), What: "Snapshot Received",
		More: fmt.Sprintf("%s@%s from %s to %s (%s)", s.relPath, btrfsUnbasedName(s.snapshotName), s.peerName, s.ID, formatSize(byteCount))})
}

func (s *copyServer) failureKey() string {
	return "recv:" + s.peerName + ":" + poolItemName(s.ID, s.relPath)
}

// sendBack sends a copy back, as the changes since parent when there is one.
func (s *copyServer) sendBack(parentName string) error {
	copies, err := s.checkOwnCopies()
	if err != nil {
		return err
	}
	for _, snapshotName := range []string{s.snapshotName, parentName} {
		if snapshotName != "" && !copies.hasSnapshot(snapshotName) {
			return fmt.Errorf("no copy %s@%s here", s.relPath, snapshotName)
		}
	}
	sendCommand := s.zfsSendBackCommand
	if s.FS == "btrfs" {
		sendCommand = s.btrfsSendBackCommand
	}
	transferred, done := showTransferProgress(s.peerName, poolItemName(s.ID, s.relPath), true)
	command := longCommand(sendCommand(parentName)...)
	command.Stdout, command.Stderr = io.MultiWriter(os.Stdout, transferred), os.Stderr
	err = command.Run()
	done(err)
	return err
}

// pruneCopies is by the sender's schedule. Never the newest copy, which the next send builds on.
func (s *copyServer) pruneCopies() error {
	copies, err := s.checkOwnCopies()
	if err != nil {
		return err
	}
	if !copies.hasSnapshot(s.snapshotName) {
		return sendReply(jsonObject{"ok": true, "gone": true})
	}
	if copies[len(copies)-1].name == s.snapshotName {
		return fmt.Errorf("%s@%s is the newest copy here; it stays as the base for the next send", s.relPath, s.snapshotName)
	}
	holdCount := "0"
	if s.FS == "zfs" {
		holdCount, _ = zfsGetProperty(s.copyDataset()+"@"+s.snapshotName, "userrefs")
	}
	if holdCount != "0" || btrfsHeldPattern.MatchString(s.snapshotName) {
		return fmt.Errorf("%s@%s is held here", s.relPath, s.snapshotName)
	}
	if err := s.deleteSnapshot(s.peerName+"/"+s.relPath, s.snapshotName); err != nil {
		return err
	}
	return sendReply(jsonObject{"ok": true})
}
