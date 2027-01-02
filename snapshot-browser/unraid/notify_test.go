package unraid

import "testing"

func TestLevelOf(t *testing.T) {
	for why, want := range map[string]string{
		"pool not mounted":                     "warning",
		"disks/usb not mounted":                "warning",
		"backup is not mounted here right now": "warning",
		"tower does not offer /mnt/backup to this server (or it is not mounted there)": "warning",
		"ssh: connect to host 192.0.2.9 port 22: No route to host":                     "warning",
		"ssh: connect to host tower port 22: Connection timed out":                     "warning",
		"the connection was lost":                                                      "warning",
		"the array is stopping here; try again later":                                  "warning",
		"the connection was lost; no space left":                                       "alert",
		"The new dataset is not mounted, nothing changed":                              "alert",
		"no such subvolume":              "alert",
		"2 snapshots could not be taken": "alert",
	} {
		if got := failureLevel(why); got != want {
			t.Errorf("%q is %s, want %s", why, got, want)
		}
	}
}
