//go:build linux

package blocklayout

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPhysicalLayoutIncludesPartitionHoldersAndExcludesPseudoDisks(t *testing.T) {
	sys := t.TempDir()
	for _, d := range []string{"vda", "vdb", "loop0", "dm-0", "sr0"} {
		path := filepath.Join("block", d)
		if err := os.MkdirAll(filepath.Join(sys, path, "device"), 0700); err != nil {
			t.Fatal(err)
		}
		size := "4194304\n"
		if d == "vdb" {
			size = "2097151\n"
		}
		writeLayoutFixture(t, sys, path+"/size", size)
	}
	writeLayoutFixture(t, sys, "block/vda/dev", "252:0")
	writeLayoutFixture(t, sys, "block/vda/vda1/dev", "252:1")
	writeLayoutFixture(t, sys, "block/vda/vda1/partition", "1")
	writeLayoutFixture(t, sys, "block/vda/vda1/holders/dm-1/dev", "254:1")
	disks, err := ReadDisks(sys)
	if err != nil || len(disks) != 1 || disks[0].Name != "vda" || disks[0].Bytes != 2<<30 {
		t.Fatalf("physical disks = %+v, error = %v", disks, err)
	}
	children := disks[0].Children
	if len(children) != 2 || children[0].Name != "vda1" || children[0].Kind != "partition" ||
		children[1].Name != "dm-1" || children[1].Parent != "vda1" || children[1].Number != "254:1" {
		t.Fatalf("children = %+v", children)
	}
	writeLayoutFixture(t, sys, "udev/b254:1", "N:dm-1\nE:ID_FS_TYPE=ext4\n")
	if fs := Filesystem(filepath.Join(sys, "udev"), "254:1"); fs != "ext4" {
		t.Fatalf("filesystem type = %q", fs)
	}
}

func writeLayoutFixture(t *testing.T, sys, path, content string) {
	t.Helper()
	file := filepath.Join(sys, path)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
