package agent

import (
	"strings"
	"testing"
)

func TestStorageCapacitySeparatesUsedAvailableAndReservedBlocks(t *testing.T) {
	got := storageCapacity(Storage{MountPoint: "/"}, 100, 30, 25, 4096)
	if got.Status != "ok" || got.TotalBytes != 100*4096 || got.UsedBytes != 70*4096 || got.AvailableBytes != 25*4096 {
		t.Fatalf("unexpected storage capacity: %+v", got)
	}
	if got := storageCapacity(Storage{}, 100, 101, 20, 4096); got.Status != "error" || got.Error == "" {
		t.Fatalf("accepted inconsistent filesystem counters: %+v", got)
	}
}

func TestStorageAttributesDockerDataToItsFilesystem(t *testing.T) {
	mountInfo := `24 20 8:1 / / rw - ext4 /dev/sda1 rw
36 24 8:2 / /mnt/docker\040data rw - xfs /dev/sdb1 rw
42 24 0:15 / /run rw - tmpfs tmpfs rw
`
	find := func(path string) (filesystemMount, error) {
		return matchingMount(strings.NewReader(mountInfo), path)
	}
	capacity := func(sample Storage) Storage {
		return storageCapacity(sample, 100, 40, 35, 4096)
	}

	for _, test := range []struct {
		name       string
		dockerRoot string
		count      int
		mount      string
		filesystem string
		status     string
	}{
		{"shared root", "/var/lib/docker", 1, "/", "ext4", "ok"},
		{"separate disk with escaped spaces", "/mnt/docker data/docker", 2, "/mnt/docker data", "xfs", "ok"},
		{"similar path is not a child", "/mnt/docker database/docker", 1, "/", "ext4", "ok"},
		{"memory filesystem reports no capacity", "/run/docker", 2, "/run", "tmpfs", "error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := collectStorage(test.dockerRoot, find, capacity)
			if len(got) != test.count || got[0].MountPoint != "/" {
				t.Fatalf("unexpected filesystem rows: %+v", got)
			}
			docker := got[len(got)-1]
			if docker.DockerDataPath != test.dockerRoot || docker.MountPoint != test.mount ||
				docker.FileSystem != test.filesystem || docker.Status != test.status {
				t.Fatalf("unexpected Docker filesystem: %+v", docker)
			}
		})
	}
}
