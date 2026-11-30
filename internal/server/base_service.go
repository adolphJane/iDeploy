package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ideploy/internal/baseservice"
	"ideploy/internal/baseservice/protocol"
)

func serviceOwner(name, id string) string {
	return `[ "$(docker inspect --format '{{ index .Config.Labels "com.ideploy.service-instance" }}' ` + shellQuote(name) + ")" + `" = ` + shellQuote(id) + " ]"
}

func (r *Remote) ApplyBaseService(ctx context.Context, host Connection, instance baseservice.Instance, archive string) error {
	if !baseservice.ValidID(instance.ID) || instance.Management != baseservice.Managed {
		return errors.New("基础服务标识无效")
	}
	config, err := instance.Config.Validate()
	if err != nil {
		return err
	}
	name := baseservice.WorkloadName(instance.ID)
	dir := ".ideploy/services/" + instance.ID
	volume := name + "-data"
	prepareData := `if docker volume inspect ` + shellQuote(volume) + ` >/dev/null 2>&1; then
  [ "$(docker volume inspect --format '{{index .Labels "com.ideploy.service-instance"}}' ` + shellQuote(volume) + `)" = ` + shellQuote(instance.ID) + ` ] || { echo owner_conflict; exit 1; }
else
  docker volume create --label ` + shellQuote("com.ideploy.service-instance="+instance.ID) + " " + shellQuote(volume) + ` >/dev/null
fi`
	if config.DataDirectory != "" {
		prepareData = "data=" + shellQuote(config.DataDirectory) + `
if [ ! -d "$data" ]; then mkdir -p "$data"; fi
[ "$(cd -P "$data" && pwd -P)" = "$data" ] || { echo data_directory; exit 1; }
owner="$data/.ideploy-service-owner"
if [ -e "$owner" ]; then
  [ ! -L "$owner" ] && [ "$(cat "$owner")" = ` + shellQuote(instance.ID) + ` ] || { echo owner_conflict; exit 1; }
else
  [ -z "$(find "$data" -mindepth 1 -maxdepth 1 -print -quit)" ] || { echo data_directory; exit 1; }
  printf %s ` + shellQuote(instance.ID) + ` > "$owner"
fi`
	}
	// Only the declared data path and the stable instance directory can be written.
	// Credentials and configuration are sent as an archive through SSH stdin.
	command := `set -eu
umask 077
root="$HOME/` + dir + `"
mkdir -p "$root"
[ ! -L "$root" ] && [ ! -L "$root/config" ] && [ ! -L "$root/.operation.lock" ]
if command -v flock >/dev/null 2>&1; then
  exec 9>"$root/.operation.lock"
  flock -w 90 9 || { echo operation_busy; exit 1; }
fi
if docker container inspect ` + shellQuote(name) + ` >/dev/null 2>&1; then
  ` + serviceOwner(name, instance.ID) + ` || { echo owner_conflict; exit 1; }
fi
df -Pk "$root" | awk 'NR==2 {if ($4 > 0) ok=1} END {exit !ok}' || { echo disk_space; exit 1; }
` + prepareData + `
stage="$(mktemp -d "$root/.update.XXXXXX")"
trap 'rm -rf "$stage"' EXIT HUP INT TERM
tar -xf - -C "$stage"
if [ -d "$stage/config" ]; then
  mkdir -p "$root/config"
  chmod 0755 "$root/config"
  for item in "$stage"/config/*; do mv -f "$item" "$root/config/"; done
fi
mv -f "$stage/compose.json" "$root/compose.json"
chmod 0600 "$root/compose.json"
docker compose --project-name ` + shellQuote(name) + ` --project-directory "$root" --env-file /dev/null -f "$root/compose.json" config --quiet >/dev/null 2>&1 || { echo invalid_compose; exit 1; }
docker compose --project-name ` + shellQuote(name) + ` --project-directory "$root" --env-file /dev/null -f "$root/compose.json" up -d --no-recreate --pull never >/dev/null 2>"$stage/compose-error" || {
  if grep -Eqi 'port is already allocated|address already in use|failed to bind' "$stage/compose-error"; then echo port_conflict; else echo container_start; fi
  exit 1
}`
	if _, err := r.runTimeoutWithInput(ctx, host, command, 12*time.Minute, archive); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case strings.Contains(err.Error(), "operation_busy"):
			return errors.New("本实例在服务器上的任务仍在运行，请稍后检测后重试")
		case strings.Contains(err.Error(), "owner_conflict"):
			return errors.New("目标容器或数据卷由其他资源占用")
		case strings.Contains(err.Error(), "disk_space") || strings.Contains(err.Error(), "data_directory"):
			return errors.New("目标数据目录不可用、非空或剩余磁盘空间不足")
		case strings.Contains(err.Error(), "port_conflict"):
			return errors.New("服务监听地址或端口已被占用")
		case strings.Contains(err.Error(), "invalid_compose"):
			return errors.New("目标 Compose 无法解析服务模板")
		default:
			return errors.New("基础服务启动失败，请核对镜像拉取、监听地址和远端容器状态")
		}
	}
	return nil
}

func (r *Remote) RestartBaseService(ctx context.Context, host Connection, instanceID string) error {
	if !baseservice.ValidID(instanceID) {
		return errors.New("基础服务标识无效")
	}
	name := baseservice.WorkloadName(instanceID)
	if _, err := r.runTimeout(ctx, host, serviceOwner(name, instanceID)+" && docker restart "+shellQuote(name)+" >/dev/null", time.Minute); err != nil {
		return errors.New("未找到可重启的本实例容器")
	}
	return nil
}

func (r *Remote) InspectBaseService(ctx context.Context, host Connection, instanceID string) (ContainerRuntimeDetails, error) {
	if !baseservice.ValidID(instanceID) {
		return ContainerRuntimeDetails{}, errors.New("基础服务标识无效")
	}
	name := baseservice.WorkloadName(instanceID)
	return r.inspectOwnedServiceContainer(ctx, host, name, serviceOwner(name, instanceID))
}

func (r *Remote) inspectOwnedServiceContainer(ctx context.Context, host Connection, name, ownerCheck string) (ContainerRuntimeDetails, error) {
	id, err := r.run(ctx, host, ownerCheck+" && docker container inspect --format '{{.Id}}' "+shellQuote(name))
	if err != nil {
		return ContainerRuntimeDetails{}, errors.New("实例容器尚不可用")
	}
	details, err := r.InspectContainerRuntime(ctx, host, []string{strings.TrimSpace(id)})
	if err != nil || len(details) != 1 {
		return ContainerRuntimeDetails{}, errors.New("无法读取实例的镜像和挂载")
	}
	return details[0], nil
}

func bundledServiceCheck(arch string) ([]byte, error) {
	if arch != "amd64" && arch != "arm64" {
		return nil, errors.New("远程服务协议检查支持 Linux amd64 或 arm64")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(executable)
	name := "ideploy-service-check-linux-" + arch
	for _, subdir := range []string{"../Resources/service-check", "../service-check"} {
		if body, err := os.ReadFile(filepath.Join(dir, subdir, name)); err == nil {
			return body, nil
		}
	}
	return nil, errors.New("应用缺少此 Linux 架构的服务检测程序，请更新 iDeploy")
}

func (r *Remote) ProbeBaseService(ctx context.Context, host Connection, input protocol.Input, containerID string) error {
	arch, err := r.run(ctx, host, "uname -s && uname -m")
	if err != nil {
		return errors.New("无法在目标服务器运行服务检测")
	}
	normalized := map[string]string{"Linux x86_64": "amd64", "Linux aarch64": "arm64"}[strings.Join(strings.Fields(arch), " ")]
	program, err := bundledServiceCheck(normalized)
	if err != nil {
		return err
	}
	return r.probeBaseServiceWithProgram(ctx, host, input, containerID, program)
}

func (r *Remote) probeBaseServiceWithProgram(ctx context.Context, host Connection, input protocol.Input, containerID string, program []byte) error {
	hash := sha256.Sum256(program)
	name := "service-check-" + hex.EncodeToString(hash[:16])
	location := `"$HOME/.ideploy/tools/` + name + `"`
	if _, err := r.run(ctx, host, "test -x "+location); err != nil {
		install := `set -eu; umask 077; mkdir -p "$HOME/.ideploy/tools"; tmp="$(mktemp "$HOME/.ideploy/tools/.service-check.XXXXXX")"
trap 'rm -f "$tmp"' EXIT HUP INT TERM
cat > "$tmp"; chmod 0755 "$tmp"; mv -f "$tmp" ` + location
		if _, err := r.runTimeoutWithInput(ctx, host, install, time.Minute, string(program)); err != nil {
			return errors.New("无法在目标服务器准备服务检测程序")
		}
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return err
	}
	command := location
	if containerID != "" {
		if !validContainerID(containerID) {
			return errors.New("应用容器标识无效")
		}
		command = `image="$(docker inspect --format '{{.Image}}' ` + shellQuote(containerID) + `)" && docker run --rm -i --read-only --cap-drop ALL --security-opt=no-new-privileges --network ` +
			shellQuote("container:"+containerID) + ` --mount "type=bind,source=$HOME/.ideploy/tools/` + name + `,target=/ideploy-service-check,readonly" --entrypoint /ideploy-service-check "$image"`
	}
	if _, err := r.runTimeoutWithInput(ctx, host, command, 44*time.Second, string(payload)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Only protocol errors emitted by the bundled checker reach the task.
		for _, prefix := range []string{"Kafka ", "Redis ", "Nacos ", "应用网络", "无法授予 Nacos", "无法创建 Nacos", "无法配置 Kafka", "无法设置 Kafka", "无法为应用预建 Kafka", "首次部署 Nacos", "该数据库已属于", "应用服务器无法通过"} {
			detail := strings.TrimSpace(err.Error())
			if strings.HasPrefix(detail, prefix) && !strings.ContainsAny(detail, "\r\n") && len(detail) < 240 {
				return errors.New(detail)
			}
		}
		return fmt.Errorf("%s 服务检测失败，请核对网络、认证和授权", input.Kind)
	}
	return nil
}

func (r *Remote) VerifyServicePort(ctx context.Context, host Connection, instance baseservice.Instance) error {
	if _, err := r.InspectBaseService(ctx, host, instance.ID); err == nil {
		return nil
	}
	node := instance.Nodes[0]
	ports := []int{node.Port}
	if instance.Kind == baseservice.Nacos {
		ports = append(ports, node.Port+1000)
	}
	listening, err := r.ListListeningPorts(ctx, host)
	if err != nil {
		return err
	}
	for _, port := range ports {
		for _, current := range listening {
			if current.Port != port || current.Protocol != "tcp" {
				continue
			}
			for _, address := range current.BindAddresses {
				if address == instance.BindIP || address == "0.0.0.0" || address == "::" || address == "*" {
					return errors.New("服务端口 " + strconv.Itoa(port) + " 已被占用")
				}
			}
		}
	}
	return nil
}

func (r *Remote) PullBaseServiceImage(ctx context.Context, host Connection, image string) error {
	if err := validateImageReference(image); err != nil {
		return err
	}
	if _, err := r.InspectLocalImageID(ctx, host, image); err == nil {
		return nil
	}
	if _, err := r.runTimeout(ctx, host, "docker pull "+shellQuote(image)+" >/dev/null", 10*time.Minute); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("无法拉取所选 Digest，请核对镜像仓库权限、代理缓存和服务器网络")
	}
	_, err := r.InspectLocalImageID(ctx, host, image)
	return err
}
