package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/platform/toolchain"
)

func composeImageRepository(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if colon := strings.LastIndexByte(image, ':'); colon > strings.LastIndexByte(image, '/') {
		image = image[:colon]
	}
	return image
}

func pinComposeRuntime(config string, images map[string]string, service string, port int) (string, error) {
	var document struct {
		Services map[string]map[string]json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal([]byte(config), &document); err != nil || len(document.Services) == 0 {
		return "", errors.New("Compose 运行文件缺少有效服务")
	}
	if len(document.Services) != len(images) {
		return "", errors.New("Compose 运行文件的服务须与发布制品一一对应")
	}
	for name, fields := range document.Services {
		var image string
		pinned := images[name]
		if json.Unmarshal(fields["image"], &image) != nil || !pinnedImagePattern.MatchString(pinned) ||
			composeImageRepository(image) != composeImageRepository(pinned) {
			return "", fmt.Errorf("Compose 服务 %s 的镜像仓库与制品不匹配", name)
		}
		fields["image"], _ = json.Marshal(pinned)
	}
	if port != 0 {
		matches := 0
		for name, fields := range document.Services {
			if service != "" && name != service {
				continue
			}
			var ports []struct {
				Target    int    `json:"target"`
				Published string `json:"published"`
				Protocol  string `json:"protocol"`
			}
			if json.Unmarshal(fields["ports"], &ports) != nil {
				continue
			}
			for _, mapping := range ports {
				if mapping.Target == port && mapping.Published != "" && (mapping.Protocol == "" || mapping.Protocol == "tcp") {
					matches++
				}
			}
		}
		if matches != 1 {
			return "", errors.New("Compose 运行文件必须为正式入口提供唯一的已映射 TCP 端口")
		}
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(config), &root); err != nil {
		return "", err
	}
	// The deployment target determines the project name on the destination.
	delete(root, "name")
	root["services"], _ = json.Marshal(document.Services)
	encoded, err := json.Marshal(root)
	if err != nil {
		return "", err
	}
	snapshot, err := pinnedComposeManifest(string(encoded))
	if err != nil {
		return "", err
	}
	if len(snapshot) > 900*1024 {
		return "", errors.New("Compose 运行快照超过 900 KB")
	}
	return snapshot, nil
}

func composeRuntimeDocument(contents []byte) ([]byte, error) {
	var document map[string]any
	if err := yaml.Unmarshal(contents, &document); err != nil || len(document) == 0 {
		return nil, errors.New("无法解析 Compose 运行文件")
	}
	if _, present := document["include"]; present {
		return nil, errors.New("Compose 运行文件须自包含，不能使用 include")
	}
	services, _ := document["services"].(map[string]any)
	for name, value := range services {
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("Compose 服务 %s 格式无效", name)
		}
		for _, key := range []string{"extends", "env_file", "label_file", "build", "profiles", "develop", "provider"} {
			if _, present := fields[key]; present {
				return nil, fmt.Errorf("Compose 运行文件的服务 %s 不支持 %s", name, key)
			}
		}
	}
	for _, key := range []string{"secrets", "configs"} {
		entries, _ := document[key].(map[string]any)
		for name, raw := range entries {
			entry, _ := raw.(map[string]any)
			if external, _ := entry["external"].(bool); !external {
				return nil, fmt.Errorf("Compose 运行文件的 %s %s 必须是目标服务器上的外部资源", key, name)
			}
		}
	}
	return json.Marshal(document)
}

func (s *SystemService) renderComposeRuntime(ctx context.Context, target deployment.Target, root, tag, basePath string, images map[string]string, service string, port int, releaseID string) (string, error) {
	rendered, err := s.resolveComposeRuntime(ctx, target, root, tag, basePath, releaseID)
	if err != nil {
		return "", err
	}
	return pinComposeRuntime(rendered, images, service, port)
}

func (s *SystemService) resolveComposeRuntime(ctx context.Context, target deployment.Target, root, tag, basePath, releaseID string) (string, error) {
	contents, err := readComposeRuntimeFile(root, target.ComposeRuntimePath)
	if err != nil {
		return "", err
	}
	document, err := composeRuntimeDocument(contents)
	if err != nil {
		return "", err
	}
	values, err := s.resolveDeploymentEnvironment(ctx, target.ID)
	if err != nil {
		return "", err
	}
	if err := s.addDeploymentDatabaseVariables(ctx, target, values); err != nil {
		return "", err
	}
	serviceConfiguration, err := s.serviceReleaseConfiguration(ctx, releaseID)
	if err != nil {
		return "", err
	}
	if err := mergeServiceVariables(values, serviceConfiguration.Variables); err != nil {
		return "", err
	}
	values["IMAGE_TAG"], values["IDEPLOY_BASE_PATH"] = tag, basePath
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "HOME" || name == "PATH" || strings.HasPrefix(name, "COMPOSE_") || strings.HasPrefix(name, "DOCKER_") {
			return "", fmt.Errorf("Compose 运行变量 %s 与 Docker 保留配置冲突", name)
		}
		env = append(env, name+"="+values[name])
	}
	docker, err := toolchain.ResolveExecutable(ctx, "docker")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, docker.Path, "compose", "--project-name", target.WorkloadName, "--env-file", "/dev/null", "-f", "-", "config", "--format", "json", "--no-path-resolution", "--no-env-resolution")
	cmd.Dir, cmd.Env, cmd.Stdin = root, env, strings.NewReader(string(document))
	var warnings bytes.Buffer
	cmd.Stderr = &warnings
	rendered, err := cmd.Output()
	if err != nil {
		return "", errors.New("Compose 运行文件解析失败，请核对变量引用和 Compose 语法")
	}
	if strings.Contains(warnings.String(), "Defaulting to a blank string") {
		return "", errors.New("Compose 运行文件引用了未配置的变量")
	}
	if err := validateComposeRuntimeMountPaths(rendered); err != nil {
		return "", err
	}
	return string(rendered), nil
}

func snapshotPushedComposeRuntime(ctx context.Context, store *deployment.Store, releaseID string, target deployment.Target, image, revision, artifact, config string, intent domain.PublishPath) (string, error) {
	// A pushed version must stay reserved even if the runtime template cannot
	// be paired with its images. Only the paired snapshot can be deployed.
	if err := store.UpdateRelease(ctx, releaseID, deployment.ReleasePushing, "镜像已推送，正在生成 Compose 运行快照", image, revision, ""); err != nil {
		return "", err
	}
	images, err := releaseImageReferences(target, image, artifact)
	if err != nil {
		return "", fmt.Errorf("镜像已推送，但无法读取固定镜像列表: %w", err)
	}
	snapshot, err := pinComposeRuntime(config, images, intent.ServiceName, intent.ContainerPort)
	if err != nil {
		return "", fmt.Errorf("镜像已推送，无法生成 Compose 运行快照；请修正运行文件后使用新版本发布: %w", err)
	}
	return snapshot, nil
}

func readComposeRuntimeFile(root, relative string) ([]byte, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errors.New("项目目录不可用")
	}
	file, err := secureProjectFile(resolvedRoot, relative)
	if err != nil {
		return nil, err
	}
	file, err = filepath.EvalSymlinks(file)
	if err != nil {
		return nil, errors.New("Compose 运行文件不存在")
	}
	within, err := filepath.Rel(resolvedRoot, file)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return nil, errors.New("Compose 运行文件须位于项目内")
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2*1024*1024 {
		return nil, errors.New("Compose 运行文件不可读或超过 2 MB")
	}
	contents, err := os.ReadFile(file)
	if err != nil {
		return nil, errors.New("读取 Compose 运行文件失败")
	}
	return contents, nil
}

func validateComposeRuntimeMountPaths(rendered []byte) error {
	var snapshot composeRuntimeSnapshot
	if err := json.Unmarshal(rendered, &snapshot); err != nil {
		return errors.New("Compose 运行文件输出无效")
	}
	for name, service := range snapshot.Services {
		for _, mount := range service.Volumes {
			if mount.Type == "bind" && !path.IsAbs(mount.Source) {
				return fmt.Errorf("Compose 服务 %s 的绑定挂载须使用目标服务器上的绝对路径", name)
			}
		}
	}
	return nil
}
