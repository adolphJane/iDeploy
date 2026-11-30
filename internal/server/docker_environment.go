package server

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"
)

type DockerEnvironment struct {
	OS           string   `json:"os"`
	OSVersion    string   `json:"osVersion"`
	Architecture string   `json:"architecture"`
	Installed    bool     `json:"installed"`
	Ready        bool     `json:"ready"`
	Compose      bool     `json:"compose"`
	Version      string   `json:"version"`
	CanInstall   bool     `json:"canInstall"`
	PrivateIPs   []string `json:"privateIps"`
	Detail       string   `json:"detail"`
}

func (r *Remote) InspectDockerEnvironment(ctx context.Context, host Connection) (DockerEnvironment, error) {
	out, err := r.runTimeout(ctx, host, `printf 'arch=%s\n' "$(uname -m)"
if [ -r /etc/os-release ]; then
  . /etc/os-release
  printf 'os=%s\nrelease=%s\n' "$ID" "$VERSION_ID"
fi
if command -v docker >/dev/null 2>&1; then
  echo installed=1
  if version="$(docker version --format '{{.Server.Version}}' 2>/dev/null)" && [ -n "$version" ]; then
    printf 'version=%s\n' "$version"
    echo ready=1
  fi
  if docker compose version >/dev/null 2>&1; then echo compose=1; fi
fi
if [ "$(id -u)" = 0 ] || (command -v sudo >/dev/null 2>&1 && sudo -n true >/dev/null 2>&1); then echo privileged=1; fi
if command -v ip >/dev/null 2>&1; then ip -o -4 addr show scope global | awk '{split($4,a,"/"); print "ip=" a[1]}'; fi
`, 18*time.Second)
	if err != nil {
		return DockerEnvironment{}, errors.New(connectionFailureDetail(host, err))
	}
	return parseDockerEnvironment(out), nil
}

func parseDockerEnvironment(out string) DockerEnvironment {
	state := DockerEnvironment{PrivateIPs: []string{}}
	privileged := false
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "os":
			state.OS = value
		case "release":
			state.OSVersion = value
		case "arch":
			switch value {
			case "x86_64":
				state.Architecture = "amd64"
			case "aarch64":
				state.Architecture = "arm64"
			}
		case "version":
			state.Version = value
		case "ready":
			state.Ready = value == "1"
		case "compose":
			state.Compose = value == "1"
		case "installed":
			state.Installed = value == "1"
		case "privileged":
			privileged = value == "1"
		case "ip":
			if ip, err := netip.ParseAddr(value); err == nil && ip.IsPrivate() {
				state.PrivateIPs = append(state.PrivateIPs, value)
			}
		}
	}
	supported := state.Architecture != "" && (state.OS == "ubuntu" && (state.OSVersion == "22.04" || state.OSVersion == "24.04") ||
		state.OS == "debian" && (state.OSVersion == "12" || state.OSVersion == "13"))
	state.CanInstall = privileged && supported && (!state.Installed || state.Ready && !state.Compose)
	switch {
	case state.Ready && state.Compose:
		state.Detail = "Docker 与 Compose 已就绪"
	case state.Installed && !state.Ready:
		state.Detail = "Docker 已安装，请检查 daemon 和当前 SSH 用户的 Docker 权限"
	case state.CanInstall:
		state.Detail = "可由 iDeploy 安装所需的 Docker 组件"
	case !supported:
		state.Detail = "此系统需要手工准备 Docker 和 Compose"
	default:
		state.Detail = "自动安装需要 root 或可非交互运行的 sudo"
	}
	return state
}

const installDockerScript = `set -eu
. /etc/os-release
case "$ID:$VERSION_ID:${VERSION_CODENAME:-}" in
  ubuntu:22.04:jammy|ubuntu:24.04:noble|debian:12:bookworm|debian:13:trixie) ;;
  *) echo unsupported_os; exit 1 ;;
esac
case "$(dpkg --print-architecture)" in amd64|arm64) ;; *) echo unsupported_arch; exit 1;; esac
as_root() {
  if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n "$@"; fi
}
apt_run() { as_root env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 "$@"; }
if command -v docker >/dev/null 2>&1; then
  docker version --format '{{.Server.Version}}' >/dev/null
  if docker compose version >/dev/null 2>&1; then exit 0; fi
  dpkg-query -W -f='${Status}\n' docker-ce 2>/dev/null | grep -qx 'install ok installed' || { echo existing_engine; exit 1; }
  packages=docker-compose-plugin
else
  for pkg in docker.io docker-compose docker-compose-v2 docker-doc docker-buildx podman-docker containerd runc; do
    if dpkg-query -W -f='${Status}\n' "$pkg" 2>/dev/null | grep -qx 'install ok installed'; then echo package_conflict; exit 1; fi
  done
  packages="docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin iproute2"
fi
if ! command -v curl >/dev/null 2>&1 || ! test -r /etc/ssl/certs/ca-certificates.crt; then
  apt_run update >/dev/null
  apt_run install -y ca-certificates curl >/dev/null
fi
as_root install -d -m 0755 /etc/apt/keyrings
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
repo="https://download.docker.com/linux/$ID"
curl -fsSL --retry 2 "$repo/gpg" -o "$tmp/docker.asc"
printf 'Types: deb\nURIs: %s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: /etc/apt/keyrings/docker.asc\n' "$repo" "$VERSION_CODENAME" "$(dpkg --print-architecture)" > "$tmp/docker.sources"
for path in /etc/apt/sources.list.d/docker.list /etc/apt/sources.list.d/docker.sources /etc/apt/keyrings/docker.asc; do
  if [ -e "$path" ] && ! cmp -s "$path" "$tmp/${path##*/}"; then echo existing_repo; exit 1; fi
done
as_root install -m 0644 "$tmp/docker.asc" /etc/apt/keyrings/docker.asc
as_root install -m 0644 "$tmp/docker.sources" /etc/apt/sources.list.d/docker.sources
apt_run update >/dev/null
apt_run install -y $packages >/dev/null
if [ "$(id -u)" != 0 ] && [ "$packages" != docker-compose-plugin ]; then
  as_root usermod -aG docker "$(id -un)"
fi
`

func (r *Remote) InstallDockerEnvironment(ctx context.Context, host Connection) error {
	state, err := r.InspectDockerEnvironment(ctx, host)
	if err != nil {
		return err
	}
	if state.Ready && state.Compose {
		return nil
	}
	if !state.CanInstall {
		return errors.New(state.Detail)
	}
	if _, err := r.runTimeoutWithInput(ctx, host, "sh -s", 18*time.Minute, installDockerScript); err != nil {
		switch {
		case strings.Contains(err.Error(), "package_conflict"):
			return errors.New("服务器已有与官方 Docker 套件冲突的软件包，请先核对现有运行时")
		case strings.Contains(err.Error(), "existing_repo"):
			return errors.New("检测到已有 Docker APT 配置，请检查仓库或安装 Compose")
		case strings.Contains(err.Error(), "existing_engine"):
			return errors.New("当前 Docker 安装来源需要手工配置 Compose")
		default:
			return errors.New("Docker 安装未完成，请检查 APT 网络、软件包状态和 sudo 权限")
		}
	}
	state, err = r.InspectDockerEnvironment(ctx, host)
	if err != nil {
		return err
	}
	if !state.Ready || !state.Compose {
		return errors.New(state.Detail)
	}
	return nil
}
