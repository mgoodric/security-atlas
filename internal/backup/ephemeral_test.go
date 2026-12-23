package backup

import (
	"strings"
	"testing"
)

func TestEphemeralMount(t *testing.T) {
	t.Parallel()
	const container = `612 500 0:120 / / rw,relatime - overlay overlay rw,lowerdir=/a
613 612 0:123 / /proc rw - proc proc rw
`
	cases := []struct {
		name, mounts, dir string
		want              bool
	}{
		{"container writable layer", container, "/var/lib/atlas/backups", true},
		{"named volume above the dir", container + "700 612 254:1 /docker/volumes/d/_data /var/lib/atlas rw - ext4 /dev/vda1 rw\n", "/var/lib/atlas/backups", false},
		{"volume at a sibling prefix", container + "700 612 254:1 /x /var/lib/atl rw - ext4 /dev/vda1 rw\n", "/var/lib/atlas/backups", true},
		{"tmpfs", container + "700 612 0:9 / /var/lib/atlas rw - tmpfs tmpfs rw\n", "/var/lib/atlas/backups", true},
		{"emptyDir", container + "700 612 254:1 /var/lib/kubelet/pods/u/volumes/kubernetes.io~empty-dir/b /backups rw - ext4 /dev/vda1 rw\n", "/backups", true},
		{"later mount hides earlier", container + "700 612 0:9 / /backups rw - tmpfs tmpfs rw\n701 612 254:1 /x /backups rw - ext4 /dev/vda1 rw\n", "/backups", false},
		{"escaped space", container + "700 612 254:1 /x /my\\040backups rw - ext4 /dev/vda1 rw\n", "/my backups", false},
		{"bare host", "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", "/var/lib/atlas/backups", false},
		{"unreadable table", "garbage\n", "/backups", false},
	}
	for _, c := range cases {
		if got := ephemeralMount(strings.NewReader(c.mounts), c.dir); got != c.want {
			t.Errorf("%s: ephemeralMount(%q) = %v, want %v", c.name, c.dir, got, c.want)
		}
	}
}

func TestConfigFromLookupEnabled(t *testing.T) {
	t.Parallel()
	cases := []struct {
		value   string
		set     bool
		enabled bool
		invalid string
	}{
		{set: false, enabled: true},
		{set: true, value: "", enabled: true},
		{set: true, value: "true", enabled: true},
		{set: true, value: "false", enabled: false},
		{set: true, value: "0", enabled: false},
		{set: true, value: "off", enabled: true, invalid: "off"},
	}
	for _, c := range cases {
		cfg := configFromLookup(func(k string) (string, bool) {
			if k == "ATLAS_BACKUP_ENABLED" && c.set {
				return c.value, true
			}
			return "", false
		})
		if cfg.Enabled != c.enabled || cfg.InvalidEnabled != c.invalid {
			t.Errorf("value %q set=%v: Enabled=%v Invalid=%q, want %v %q",
				c.value, c.set, cfg.Enabled, cfg.InvalidEnabled, c.enabled, c.invalid)
		}
	}
}
