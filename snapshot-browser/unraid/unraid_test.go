package unraid

import "testing"

func TestPoolID(t *testing.T) {
	for path, want := range map[string]string{"/mnt/cache": "cache", "/mnt/disks/usb one": "disks/usb one", "/mnt/disk1": "disk1",
		"/mnt/cache/system/docker": "", "/mnt": "", "/boot": ""} {
		if id, ok := PoolID(path); id != want || ok != (want != "") {
			t.Errorf("%s: %q %v", path, id, ok)
		}
	}
}

func TestDisks(t *testing.T) {
	disks := parseDisks("[\"disk1\"]\nname=\"disk1\"\ndevice=\"sdx\"\nspundown=\"1\"\n[\"cache\"]\ndevice=\"sdy\"\nspundown=\"0\"\n")
	for device, want := range map[string]string{"md1p1": "sdx", "md1": "sdx", "md9p1": "", "sdy1": "sdy", "sdaa": "sdaa", "nvme0n1p1": ""} {
		if got := disks.Drive(device); got != want {
			t.Errorf("%s is on %q, want %q", device, got, want)
		}
	}
	if !disks.Sleeping("sdx") || disks.Sleeping("sdy") {
		t.Error("sdx sleeps, sdy does not")
	}
}

func TestDockerFolder(t *testing.T) {
	for setting, want := range map[string]string{"/mnt/user/system/docker/": "system/docker", "/mnt/cache/docker": "docker",
		"/mnt/other/docker": "", "/mnt/user/system/docker/docker.img": "", "": ""} {
		if got := dockerFolder("DOCKER_ENABLED=\"yes\"\nDOCKER_IMAGE_FILE=\""+setting+"\"\n", "cache"); got != want {
			t.Errorf("%s is %q, want %q", setting, got, want)
		}
	}
}
