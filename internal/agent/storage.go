package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Storage struct {
	Status         string `json:"status"`
	MountPoint     string `json:"mountPoint"`
	FileSystem     string `json:"fileSystem,omitempty"`
	DockerDataPath string `json:"dockerDataPath,omitempty"`
	TotalBytes     uint64 `json:"totalBytes"`
	AvailableBytes uint64 `json:"availableBytes"`
	UsedBytes      uint64 `json:"usedBytes"`
	Error          string `json:"error,omitempty"`
}

type filesystemMount struct {
	path, kind string
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")

func matchingMount(input io.Reader, path string) (filesystemMount, error) {
	var best filesystemMount
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := strings.Fields(scanner.Text())
		if len(line) < 10 {
			continue
		}
		separator := 6
		for separator < len(line) && line[separator] != "-" {
			separator++
		}
		if separator+3 >= len(line) {
			continue
		}
		mount := mountEscapes.Replace(line[4])
		if len(mount) >= len(best.path) && (path == mount || strings.HasPrefix(path, strings.TrimSuffix(mount, "/")+"/")) {
			best = filesystemMount{path: mount, kind: line[separator+1]}
		}
	}
	if err := scanner.Err(); err != nil {
		return filesystemMount{}, err
	}
	if best.path == "" {
		return filesystemMount{}, errors.New("未找到文件系统挂载点")
	}
	return best, nil
}

func mountFor(path string) (filesystemMount, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return filesystemMount{}, err
	}
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return filesystemMount{}, err
	}
	defer file.Close()
	return matchingMount(file, resolved)
}

// DiscoverDockerRoot returns the daemon's data path when it can be determined.
func DiscoverDockerRoot() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.DockerRootDir}}").Output()
	path := strings.TrimSpace(string(output))
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	return path
}

func storageCapacity(sample Storage, blocks, free, available, blockSize uint64) Storage {
	if blockSize == 0 || blocks == 0 || free > blocks || blocks > math.MaxUint64/blockSize {
		sample.Status = "error"
		sample.Error = "文件系统返回的容量无效"
		return sample
	}
	// Free includes blocks reserved for privileged users. Available omits them.
	sample.TotalBytes = blocks * blockSize
	sample.UsedBytes = (blocks - free) * blockSize
	sample.AvailableBytes = min(free, available) * blockSize
	sample.Status = "ok"
	return sample
}

func readStorage(dockerRoot string) []Storage {
	return collectStorage(dockerRoot, mountFor, readStorageCapacity)
}

func collectStorage(dockerRoot string, findMount func(string) (filesystemMount, error), capacity func(Storage) Storage) []Storage {
	root := storageForPath("/", findMount)
	if root.Status != "error" {
		root = capacity(root)
	}
	if dockerRoot == "" {
		return []Storage{root}
	}
	docker := storageForPath(dockerRoot, findMount)
	if docker.MountPoint != "" && docker.MountPoint == root.MountPoint {
		root.DockerDataPath = dockerRoot
		return []Storage{root}
	}
	docker.DockerDataPath = dockerRoot
	if docker.Status != "error" {
		docker = capacity(docker)
	}
	return []Storage{root, docker}
}

func storageForPath(path string, findMount func(string) (filesystemMount, error)) Storage {
	mount, err := findMount(path)
	if err != nil {
		return Storage{Status: "error", Error: err.Error()}
	}
	sample := Storage{MountPoint: mount.path, FileSystem: mount.kind}
	switch mount.kind {
	case "tmpfs", "devtmpfs", "ramfs", "proc", "sysfs", "cgroup", "cgroup2", "devpts":
		sample.Status = "error"
		sample.Error = fmt.Sprintf("该路径使用 %s，无法提供磁盘容量", mount.kind)
	}
	return sample
}

func readStorageCapacity(sample Storage) Storage {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(sample.MountPoint, &stat); err != nil {
		sample.Status = "error"
		sample.Error = err.Error()
		return sample
	}
	return storageCapacity(sample, stat.Blocks, stat.Bfree, stat.Bavail, statfsBlockSize(stat))
}
