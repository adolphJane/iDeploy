package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/platform/toolchain"
	"ideploy/internal/project"
	"ideploy/internal/registry"
	"ideploy/internal/server"
)

type DeploymentPreflightInput struct {
	DeploymentID  string `json:"deploymentId"`
	RegistryID    string `json:"registryId"`
	RequestID     string `json:"requestId,omitempty"`
	FQDN          string `json:"fqdn,omitempty"`
	PathPrefix    string `json:"pathPrefix,omitempty"`
	ServiceName   string `json:"serviceName,omitempty"`
	ContainerPort int    `json:"containerPort,omitempty"`
}

type DeploymentPreflightCheckView struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type DeploymentPreflightView struct {
	RuntimePolicyRevision int64                          `json:"runtimePolicyRevision"`
	RuntimeChecks         []deployment.RuntimeCheck      `json:"runtimeChecks,omitempty"`
	OK                    bool                           `json:"ok"`
	DeploymentID          string                         `json:"deploymentId"`
	Checks                []DeploymentPreflightCheckView `json:"checks"`
	BaseImages            []string                       `json:"baseImages"`
	SuggestedPorts        []int                          `json:"suggestedPorts"`
}

type DeploymentPreflightProgressView struct {
	Stage     int                            `json:"stage"`
	Total     int                            `json:"total"`
	Detail    string                         `json:"detail"`
	Checks    []DeploymentPreflightCheckView `json:"checks"`
	Completed bool                           `json:"completed"`
}

type preflightProgressEntry struct {
	view      DeploymentPreflightProgressView
	updatedAt time.Time
}

func (s *SystemService) GetPreflightProgress(requestID string) (DeploymentPreflightProgressView, error) {
	if strings.TrimSpace(requestID) == "" {
		return DeploymentPreflightProgressView{}, errors.New("request_id is required")
	}
	s.preflightMu.RLock()
	entry, found := s.preflightProgress[requestID]
	s.preflightMu.RUnlock()
	if !found {
		return DeploymentPreflightProgressView{}, nil
	}
	return entry.view, nil
}

func (s *SystemService) setPreflightProgress(requestID string, stage int, detail string, checks []DeploymentPreflightCheckView, completed bool) {
	if requestID == "" {
		return
	}
	s.preflightMu.Lock()
	defer s.preflightMu.Unlock()
	if s.preflightProgress == nil {
		s.preflightProgress = make(map[string]preflightProgressEntry)
	}
	for id, entry := range s.preflightProgress {
		if time.Since(entry.updatedAt) > 10*time.Minute {
			delete(s.preflightProgress, id)
		}
	}
	s.preflightProgress[requestID] = preflightProgressEntry{
		view: DeploymentPreflightProgressView{
			Stage: stage, Total: 5, Detail: detail,
			Checks: append([]DeploymentPreflightCheckView{}, checks...), Completed: completed,
		},
		updatedAt: time.Now(),
	}
}

var publishedPortPattern = regexp.MustCompile(`([0-9]{1,5})->`)

func (s *SystemService) PreflightDeployment(input DeploymentPreflightInput) (DeploymentPreflightView, error) {
	input.DeploymentID = strings.TrimSpace(input.DeploymentID)
	input.RegistryID = strings.TrimSpace(input.RegistryID)
	if input.DeploymentID == "" || input.RegistryID == "" {
		return DeploymentPreflightView{}, errors.New("deployment_id and registry_id are required")
	}
	stageIndex, stageDetail := 1, "正在读取部署配置与项目源码"
	checks := []DeploymentPreflightCheckView{}
	updateProgress := func() { s.setPreflightProgress(input.RequestID, stageIndex, stageDetail, checks, false) }
	setStage := func(index int, detail string) {
		stageIndex, stageDetail = index, detail
		updateProgress()
	}
	updateProgress()
	defer func() { s.setPreflightProgress(input.RequestID, stageIndex, "检查已结束", checks, true) }()
	deployments, err := s.deploymentStore()
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	projects, err := s.projectStore()
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	servers, err := s.serverStore()
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	registries, err := s.registryStore()
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	ctx, cancel := s.credentialTimeout(3 * time.Minute)
	defer cancel()
	target, err := deployments.Get(ctx, input.DeploymentID)
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	projectValue, err := projects.Get(ctx, target.ProjectID)
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	host, err := servers.Get(ctx, target.ServerID)
	if err != nil {
		return DeploymentPreflightView{}, err
	}
	registryValue, err := registries.Get(ctx, input.RegistryID)
	if err != nil {
		return DeploymentPreflightView{}, err
	}

	view := DeploymentPreflightView{OK: true, DeploymentID: target.ID, Checks: []DeploymentPreflightCheckView{}, BaseImages: []string{}, SuggestedPorts: []int{}}
	add := func(id, status, detail string) {
		view.Checks = append(view.Checks, DeploymentPreflightCheckView{ID: id, Status: status, Detail: detail})
		checks = view.Checks
		updateProgress()
		if status == "failed" {
			view.OK = false
		}
	}
	if target.BuildMode == deployment.BuildRemote {
		if projectValue.SourceKind != project.SourceGit || target.WorkloadKind == "compose" && projectValue.ComposePath == "" {
			add("remote_source", "failed", "远端构建需要 Git 来源，Compose 部署还需要配置 Compose 文件")
		} else {
			add("remote_source", "ok", "远端构建将使用 Git 固定提交")
		}
		workspace, workspaceErr := s.GetSharedWorkspaceStatus()
		if workspaceErr != nil || workspace.Mode != "shared" {
			add("remote_service", "failed", "请先连接 iDeploy 服务并启用共享工作区")
		} else {
			serviceState, stateErr := s.GetSharedServerStatus(workspace.ServerID)
			if stateErr != nil || !serviceState.Healthy || !serviceState.WorkerRunning {
				add("remote_service", "failed", "iDeploy 服务或构建执行器未就绪")
			} else if err := s.checkRemoteBuildWorker(ctx, workspace.ServerID, target.WorkloadKind == "compose"); err != nil {
				add("remote_service", "failed", err.Error())
			} else {
				add("remote_service", "ok", "iDeploy 服务与构建工具已就绪")
			}
		}
	}
	if input.FQDN == "" || input.PathPrefix == "" || input.ContainerPort < 1 || input.ContainerPort > 65535 {
		add("internal_ingress", "failed", "请选择入口域名、单级项目路径和应用容器端口")
		return view, nil
	}
	if _, err := domain.NormalizeSharedPath(input.PathPrefix); err != nil {
		add("internal_ingress", "failed", err.Error())
		return view, nil
	}

	root := projectValue.LocalPath
	cleanup := func() {}
	if projectValue.SourceKind == project.SourceGit {
		source, prepareErr := prepareReleaseSource(ctx, projectValue, s.cacheDirectory(), discardJobReporter{})
		if prepareErr != nil {
			add("source", "failed", prepareErr.Error())
		} else {
			root, cleanup = source.root, source.cleanup
			add("source", "ok", "Git 源码已检出并可用于检查")
		}
	} else if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
		add("source", "failed", "本地项目目录不可用")
	} else {
		add("source", "ok", "本地项目目录可访问")
	}
	defer cleanup()

	if root != "" {
		if target.WorkloadKind == "compose" {
			path, pathErr := secureProjectFile(root, projectValue.ComposePath)
			if pathErr != nil || projectValue.ComposePath == "" {
				add("compose", "failed", "Compose 文件未正确配置")
			} else if _, statErr := os.Stat(path); statErr != nil {
				add("compose", "failed", "Compose 文件不存在: "+projectValue.ComposePath)
			} else {
				add("compose", "ok", "Compose 文件可读取: "+projectValue.ComposePath)
			}
			if target.ComposeRuntimePath != "" {
				contents, err := readComposeRuntimeFile(root, target.ComposeRuntimePath)
				if err == nil {
					_, err = composeRuntimeDocument(contents)
				}
				if err != nil {
					add("compose_runtime", "failed", err.Error())
				} else {
					add("compose_runtime", "ok", "Compose 运行文件可读取")
				}
			}
		} else {
			dockerfile, pathErr := secureProjectFile(root, projectValue.DockerfilePath)
			if pathErr != nil || projectValue.DockerfilePath == "" {
				add("dockerfile", "failed", "Dockerfile 未正确配置")
			} else if contents, readErr := os.ReadFile(dockerfile); readErr != nil {
				add("dockerfile", "failed", "Dockerfile 无法读取: "+readErr.Error())
			} else {
				view.BaseImages = filterInspectableBaseImages(dockerfileBaseImages(string(contents)))
				add("dockerfile", "ok", fmt.Sprintf("Dockerfile 可读取，发现 %d 个基础镜像", len(view.BaseImages)))
			}
		}
	}

	setStage(2, "正在检查发布仓库和构建代理")
	if target.BuildMode != deployment.BuildRemote && registryValue.Status != registry.StatusHealthy {
		add("registry_push", "failed", "发布仓库尚未通过登录测试")
	} else if _, credentialErr := s.registryPasswordForRelease(ctx, registryValue, target.BuildMode == deployment.BuildRemote); credentialErr != nil {
		add("registry_push", "failed", credentialErr.Error())
	} else {
		add("registry_push", "ok", "发布仓库连接及推送凭据可用")
	}

	proxySettings := BuildProxySettingsInput{Mode: "disabled", Rules: []BuildProxyRule{}}
	db, proxyErr := s.systemDatabase()
	if proxyErr == nil {
		proxySettings, proxyErr = loadBuildProxySettings(ctx, db)
	}
	if target.BuildMode == deployment.BuildRemote {
		add("build_proxy", "warning", "远端构建当前使用服务端 Docker 默认网络")
	} else if proxyErr != nil {
		add("build_proxy", "failed", proxyErr.Error())
	} else if proxySettings.Mode == "disabled" {
		add("build_proxy", "warning", "构建代理未启用，基础镜像将使用 Docker 默认网络")
	} else {
		add("build_proxy", "ok", fmt.Sprintf("%s 模式，%d 条代理规则", proxySettings.Mode, len(proxySettings.Rules)))
	}

	setStage(3, fmt.Sprintf("正在检查基础镜像（0/%d）", len(view.BaseImages)))
	if target.BuildMode == deployment.BuildRemote {
		add("base_images", "warning", "基础镜像由远端构建执行器在构建时拉取")
	} else if len(view.BaseImages) > 0 {
		docker, dockerErr := toolchain.ResolveExecutable(ctx, "docker")
		if dockerErr != nil {
			add("base_images", "failed", dockerErr.Error())
		} else {
			// Network checks are independent. Keep their output order stable while
			// preventing one slow registry from delaying every subsequent image.
			failuresByImage := make([]string, len(view.BaseImages))
			var workers sync.WaitGroup
			var inspected atomic.Int32
			limit := make(chan struct{}, 4)
			for index, image := range view.BaseImages {
				workers.Add(1)
				go func(index int, image string) {
					defer workers.Done()
					limit <- struct{}{}
					defer func() { <-limit }()
					reference := mirroredBaseImageReference(image, proxySettings.Rules)
					inspectContext, inspectCancel := context.WithTimeout(ctx, 150*time.Second)
					defer inspectCancel()
					if _, inspectErr := runLocalCommand(inspectContext, root, nil, docker.Path, "manifest", "inspect", reference); inspectErr != nil {
						detail := compactCommandError(inspectErr)
						if errors.Is(inspectContext.Err(), context.DeadlineExceeded) {
							detail = "镜像查询超过 150 秒；请检查本机到镜像仓库的网络、仓库响应速度或代理配置"
						} else if errors.Is(inspectContext.Err(), context.Canceled) {
							detail = "发布前检查已超时，请重试"
						}
						failuresByImage[index] = image + " via " + reference + ": " + detail
					}
					completed := inspected.Add(1)
					s.setPreflightProgress(input.RequestID, 3,
						fmt.Sprintf("正在检查基础镜像（%d/%d）", completed, len(view.BaseImages)), checks, false)
				}(index, image)
			}
			workers.Wait()
			failures := make([]string, 0)
			for _, failure := range failuresByImage {
				if failure != "" {
					failures = append(failures, failure)
				}
			}
			if len(failures) > 0 {
				add("base_images", "failed", strings.Join(failures, "; "))
			} else {
				add("base_images", "ok", "所有基础镜像均可读取 manifest")
			}
		}
	}

	setStage(4, "正在检查环境变量和构建秘密")
	if target.WorkloadKind == "container" || target.ComposeRuntimePath != "" || target.WorkloadKind == "compose" && target.BuildMode == deployment.BuildRemote {
		environmentVariables, environmentErr := deployments.ListEnvironment(ctx, target.ID)
		if environmentErr != nil {
			add("environment", "failed", environmentErr.Error())
		} else {
			missing := make([]string, 0)
			for _, variable := range environmentVariables {
				if variable.Kind != deployment.EnvironmentKindSecret {
					continue
				}
				if _, secretErr := deployment.LoadEnvironmentSecret(ctx, variable.CredentialRef); secretErr != nil {
					missing = append(missing, variable.Name)
				}
			}
			if len(missing) > 0 {
				add("environment", "failed", "以下秘密变量未配置或不可用: "+strings.Join(missing, "、"))
			} else if target.WorkloadKind == "compose" && target.ComposeRuntimePath == "" {
				add("environment", "ok", fmt.Sprintf("%d 个 Compose 构建秘密可用", len(environmentVariables)))
			} else if len(environmentVariables) == 0 {
				add("environment", "warning", "尚未配置运行环境变量；如应用依赖数据库，请先补充")
			} else {
				add("environment", "ok", fmt.Sprintf("%d 个运行环境变量可用，配置版本 %d", len(environmentVariables), target.EnvironmentRevision))
			}
		}
	} else {
		add("environment", "warning", "当前版本暂未管理 Compose 环境变量")
	}

	setStage(5, "正在连接目标服务器并检查 Docker")
	remote := server.NewRemote()
	if target.DatabaseConnectionID != "" {
		if databaseErr := s.checkDeploymentDatabase(ctx, target, host); databaseErr != nil {
			add("database_connection", "failed", databaseErr.Error())
		} else {
			add("database_connection", "ok", "目标服务器可以连接所选环境的数据库端口")
		}
	}
	probe := remote.Probe(ctx, host)
	if probe.Status != server.StatusHealthy {
		add("server_connection", "failed", probe.Detail)
		return view, nil
	}
	add("server_connection", "ok", probe.Detail)
	if bindings, err := s.ListDeploymentServiceBindings(target.ID); err != nil {
		add("service_bindings", "failed", err.Error())
	} else if len(bindings) > 0 {
		if err := s.checkDeploymentServices(ctx, target, host); err != nil {
			add("service_bindings", "failed", err.Error())
		} else {
			add("service_bindings", "ok", "目标服务器的服务连接、认证和绑定变量验证通过")
		}
	}
	setStage(5, "正在读取目标 Docker 平台")
	platform, platformErr := remote.DockerPlatform(ctx, host)
	if platformErr != nil {
		add("platform", "failed", platformErr.Error())
	} else {
		add("platform", "ok", "目标 Docker 平台: "+platform)
	}
	setStage(5, "正在读取远程容器与端口")
	containers, containersErr := remote.ListContainers(ctx, host)
	if containersErr != nil {
		add("remote_runtime", "failed", containersErr.Error())
		return view, nil
	}
	add("remote_runtime", "ok", fmt.Sprintf("已读取 %d 个远程容器", len(containers)))
	policy, err := deployments.RuntimePolicy(ctx, target.ID)
	if err != nil {
		add("runtime_policy", "failed", err.Error())
	} else {
		view.RuntimePolicyRevision = policy.Revision
		if err := s.verifySharedRuntimePolicy(ctx, target, policy); err != nil {
			add("runtime_policy", "failed", err.Error())
		} else if policy.Revision != 0 {
			view.RuntimeChecks = checkRuntimeBaseline(ctx, remote, host, target, policy, containers)
			if err := runtimeCheckFailure(view.RuntimeChecks); err != nil {
				level := "warning"
				if policy.Mode == deployment.RuntimeEnforce {
					level = "failed"
				}
				add("runtime_policy", level, err.Error())
			} else {
				add("runtime_policy", "ok", fmt.Sprintf("已检查运行与持久化策略修订 %d", policy.Revision))
			}
		}
	}

	if target.WorkloadKind == "container" {
		ports := target.ContainerPorts
		if root != "" {
			if resolved, resolveErr := project.ResolveContainerPorts(root, projectValue.ContextPath, projectValue.DockerfilePath, ports); resolveErr == nil {
				ports = resolved
			}
		}
		requested := requestedHostPorts(ports)
		used := map[int]string{}
		for _, container := range containers {
			if container.Name == target.WorkloadName {
				continue
			}
			for _, port := range publishedHostPorts(container.Ports) {
				used[port] = container.Name
			}
		}
		conflicts := make([]string, 0)
		for _, port := range requested {
			if owner := used[port]; owner != "" {
				conflicts = append(conflicts, fmt.Sprintf("%d 被 %s 占用", port, owner))
			}
		}
		if len(conflicts) > 0 {
			add("remote_port", "failed", strings.Join(conflicts, "；"))
			view.SuggestedPorts = suggestAvailablePorts(requested, used)
		} else {
			add("remote_port", "ok", "配置的主机端口当前可用")
		}
		add("workload_name", "ok", workloadNameDetail(target.WorkloadName, containers))
	} else {
		add("remote_port", "warning", "Compose 端口由 Compose 文件管理，当前未进行逐服务端口解析")
	}
	setStage(5, "正在检查内部 HTTPS 入口和发布路径")
	path, pathErr := domain.NormalizeSharedPath(input.PathPrefix)
	if pathErr != nil {
		add("internal_ingress", "failed", pathErr.Error())
		return view, nil
	}
	paths, storeErr := s.domainStore()
	if storeErr != nil {
		add("internal_ingress", "failed", storeErr.Error())
		return view, nil
	}
	entry, entryErr := paths.GetInternalIngress(ctx, strings.ToLower(strings.TrimSpace(input.FQDN)))
	if entryErr != nil || entry.Status != "ready" || entry.ServerID != target.ServerID {
		add("internal_ingress", "failed", "目标服务器的内部 HTTPS 入口尚未就绪")
		return view, nil
	}
	routes, routeErr := paths.ListPathRoutes(ctx)
	if routeErr != nil {
		add("internal_ingress", "failed", routeErr.Error())
		return view, nil
	}
	for _, route := range routes {
		if route.FQDN == entry.FQDN && route.PathPrefix == path && route.DeploymentID != target.ID {
			add("internal_ingress", "failed", "此域名路径已由其他部署使用")
			return view, nil
		}
		if route.DeploymentID == target.ID && route.Status == "active" && (route.FQDN != entry.FQDN || route.PathPrefix != path) {
			add("internal_ingress", "failed", "此部署已有生效路径，请先解除旧路径")
			return view, nil
		}
	}
	if target.WorkloadKind == "container" {
		mapped := target.ContainerPorts
		if root != "" {
			if resolved, err := project.ResolveContainerPorts(root, projectValue.ContextPath, projectValue.DockerfilePath, mapped); err == nil {
				mapped = resolved
			}
		}
		matchingPort := false
		for _, mapping := range mapped {
			parts := strings.Split(strings.SplitN(mapping, "/", 2)[0], ":")
			if len(parts) < 2 {
				continue
			}
			port, err := strconv.Atoi(parts[len(parts)-1])
			if err == nil && port == input.ContainerPort {
				matchingPort = true
				break
			}
		}
		if !matchingPort {
			add("internal_ingress", "failed", "所选容器端口未在部署的端口映射中发布")
			return view, nil
		}
	}
	observed, inspectErr := s.inspectInternalIngress(ctx, entry.FQDN)
	if inspectErr != nil {
		add("internal_ingress", "failed", inspectErr.Error())
		return view, nil
	}
	if observed.Status != "ready" {
		add("internal_ingress", "failed", observed.Detail)
		return view, nil
	}
	add("internal_ingress", "ok", "HTTPS 入口已就绪，发布路径："+entry.FQDN+path)
	return view, nil
}

type discardJobReporter struct{}

func (discardJobReporter) Progress(int, string) {}
func (discardJobReporter) Log(string)           {}

func filterInspectableBaseImages(images []string) []string {
	result := make([]string, 0, len(images))
	seen := make(map[string]bool, len(images))
	for _, image := range images {
		if image == "" || image == "scratch" || strings.Contains(image, "$") || seen[image] {
			continue
		}
		seen[image] = true
		result = append(result, image)
		if len(result) == 8 {
			break
		}
	}
	return result
}

func mirroredBaseImageReference(image string, rules []BuildProxyRule) string {
	registryHost, path := "docker.io", image
	first, remainder, hasSlash := strings.Cut(image, "/")
	if hasSlash && (strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost") {
		registryHost, path = first, remainder
	} else if !hasSlash {
		path = "library/" + image
	}
	for _, rule := range rules {
		if rule.Upstream == registryHost {
			return strings.TrimSuffix(rule.Mirror, "/") + "/" + path
		}
	}
	return image
}

func requestedHostPorts(mappings []string) []int {
	set := map[int]bool{}
	for _, mapping := range mappings {
		value := strings.SplitN(mapping, "/", 2)[0]
		parts := strings.Split(value, ":")
		index := 0
		if len(parts) == 2 {
			index = 0
		} else if len(parts) >= 3 {
			index = len(parts) - 2
		}
		port, err := strconv.Atoi(parts[index])
		if err == nil && port > 0 && port <= 65535 {
			set[port] = true
		}
	}
	result := make([]int, 0, len(set))
	for port := range set {
		result = append(result, port)
	}
	sort.Ints(result)
	return result
}

func publishedHostPorts(value string) []int {
	set := map[int]bool{}
	for _, match := range publishedPortPattern.FindAllStringSubmatch(value, -1) {
		port, err := strconv.Atoi(match[1])
		if err == nil {
			set[port] = true
		}
	}
	result := make([]int, 0, len(set))
	for port := range set {
		result = append(result, port)
	}
	sort.Ints(result)
	return result
}

func suggestAvailablePorts(requested []int, used map[int]string) []int {
	start := 8080
	if len(requested) > 0 {
		start = requested[0] + 1
	}
	result := make([]int, 0, 3)
	for port := start; port <= 65535 && len(result) < 3; port++ {
		if used[port] == "" {
			result = append(result, port)
		}
	}
	return result
}

func workloadNameDetail(name string, containers []server.Container) string {
	for _, container := range containers {
		if container.Name == name {
			return fmt.Sprintf("将替换现有容器 %s（%s）", name, container.State)
		}
	}
	return "容器名称当前未被占用"
}

func compactCommandError(err error) string {
	detail := strings.Join(strings.Fields(err.Error()), " ")
	if len(detail) > 280 {
		return detail[:280] + "…"
	}
	return detail
}
