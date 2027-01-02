package unraid

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

func TestPoolID(t *testing.T) {
	for path, want := range map[string]string{"/mnt/cache": "cache", "/mnt/disks/usb one": "disks/usb one", "/mnt/disk1": "disk1",
		"/mnt/cache/system/docker": "", "/mnt": "", "/boot": ""} {
		if id, ok := FindPoolID(path); id != want || ok != (want != "") {
			t.Errorf("%s: %q %v", path, id, ok)
		}
	}
}

func TestDisks(t *testing.T) {
	disks := parseDisks("[\"disk1\"]\nname=\"disk1\"\ndevice=\"sdx\"\nspundown=\"1\"\n[\"cache\"]\ndevice=\"sdy\"\nspundown=\"0\"\n")
	for device, want := range map[string]string{"md1p1": "sdx", "md1": "sdx", "md9p1": "", "sdy1": "sdy", "sdaa": "sdaa", "nvme0n1p1": ""} {
		if got := disks.FindDrive(device); got != want {
			t.Errorf("%s is on %q, want %q", device, got, want)
		}
	}
	if !disks.IsSpunDown("sdx") || disks.IsSpunDown("sdy") {
		t.Error("sdx sleeps, sdy does not")
	}
}

func TestDockerFolder(t *testing.T) {
	for setting, want := range map[string]string{"/mnt/user/system/docker/": "system/docker", "/mnt/cache/docker": "docker",
		"/mnt/other/docker": "", "/mnt/user/system/docker/docker.img": "", "": ""} {
		if got := parseDockerFolder("DOCKER_ENABLED=\"yes\"\nDOCKER_IMAGE_FILE=\""+setting+"\"\n", "cache"); got != want {
			t.Errorf("%s is %q, want %q", setting, got, want)
		}
	}
}

func TestPublish(t *testing.T) {
	webSocketPath = filepath.Join(t.TempDir(), "s")
	web, err := net.Listen("unix", webSocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	got := make(chan string, 1)
	go func() {
		c, err := web.Accept()
		if err != nil {
			got <- err.Error()
			return
		}
		defer c.Close()
		r, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			got <- err.Error()
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = c.Write([]byte("HTTP/1.0 202 Accepted\r\n\r\n"))
		got <- r.Method + " " + r.URL.String() + " " + string(body)
	}()
	if err := PublishMessage("x", `{"a":1}`); err != nil {
		t.Fatal(err)
	}
	if s := <-got; s != `POST /pub/x?buffer_length=1 {"a":1}` {
		t.Error(s)
	}
}
