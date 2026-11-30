package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/job"
	"ideploy/internal/project"
	"ideploy/internal/registry"
	"ideploy/internal/server"
	"strings"
	"time"
)

type deploymentReleaseJob struct {
	ReleaseID   string `json:"releaseId"`
	SourceID    string `json:"sourceId,omitempty"`
	Environment string `json:"environment,omitempty"`
}

type deploymentOperationJob struct {
	ID          string `json:"id"`
	Action      string `json:"action"`
	Environment string `json:"environment,omitempty"`
}

func checkDeploymentJobTarget(task job.Job, target deployment.Target, expectedEnvironment string) error {
	if task.LockKey != "server:"+target.ServerID || expectedEnvironment != "" && target.Environment != expectedEnvironment {
		return errors.New("部署目标或环境已变更，请重新提交操作")
	}
	return nil
}

func toRemoteContainerView(c server.Container) RemoteContainerView {
	return RemoteContainerView{ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, Status: c.Status, Ports: c.Ports, Created: c.Created, ComposeProject: c.ComposeProject, Health: c.Health, OneOff: c.OneOff}
}

func (s *SystemService) GetJob(id string) (JobView, error) {
	store, _, _, err := s.readyState()
	if err != nil {
		return JobView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	value, err := store.Get(ctx, id)
	if errors.Is(err, job.ErrNotFound) {
		return s.sharedJobSummary(ctx, id)
	}
	view := toJobView(value)
	if err == nil {
		s.describeJobTarget(ctx, value, &view)
	}
	return view, err
}

func (s *SystemService) BindDeployment(id, kind, name string) error {
	store, err := s.deploymentStore()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return store.Bind(ctx, id, kind, name)
}

func (s *SystemService) ConfigureDeployment(id string, input DeploymentInput) error {
	store, err := s.deploymentStore()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if input.BuildMode == "" {
		current, err := store.Get(ctx, id)
		if err != nil {
			return err
		}
		input.BuildMode = string(current.BuildMode)
	}
	return store.Configure(ctx, id, deployment.Input{
		Environment: input.Environment, DatabaseConnectionID: input.DatabaseConnectionID, ComposeRuntimePath: input.ComposeRuntimePath,
		BuildMode:    deployment.BuildMode(input.BuildMode),
		WorkloadKind: input.WorkloadKind, WorkloadName: input.WorkloadName,
		ContainerPorts: input.ContainerPorts, RestartPolicy: input.RestartPolicy,
	})
}

func (s *SystemService) ListDeploymentReleases(deploymentID string) ([]DeploymentReleaseView, error) {
	store, err := s.deploymentStore()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, err := store.Get(ctx, deploymentID); err != nil {
		return nil, err
	}
	values, err := store.ListReleases(ctx, deploymentID, 50)
	if err != nil {
		return nil, err
	}
	result := make([]DeploymentReleaseView, 0, len(values))
	for _, value := range values {
		result = append(result, toDeploymentReleaseView(value))
	}
	return result, nil
}

// DetectDeploymentVersion returns an advisory version from the local build
// context. Git projects intentionally return an empty suggestion until their
// source is materialized locally for the release job.
func (s *SystemService) DetectDeploymentVersion(deploymentID string) (DeploymentVersionSuggestionView, error) {
	deployments, err := s.deploymentStore()
	if err != nil {
		return DeploymentVersionSuggestionView{}, err
	}
	projects, err := s.projectStore()
	if err != nil {
		return DeploymentVersionSuggestionView{}, err
	}
	ctx, cancel := s.credentialTimeout(4 * time.Second)
	defer cancel()
	target, err := deployments.Get(ctx, strings.TrimSpace(deploymentID))
	if err != nil {
		return DeploymentVersionSuggestionView{}, err
	}
	workspaceProject, err := projects.Get(ctx, target.ProjectID)
	if err != nil {
		return DeploymentVersionSuggestionView{}, err
	}
	sourceVersion, sourceName := "", "默认初始版本"
	if workspaceProject.SourceKind != project.SourceLocal {
		if workspaceProject.RefKind == project.RefTag && releaseVersionPattern.MatchString(strings.TrimSpace(workspaceProject.RefValue)) {
			sourceVersion, sourceName = strings.TrimSpace(workspaceProject.RefValue), "Git tag"
		}
	} else {
		suggestion, err := project.DetectLocalVersion(workspaceProject.LocalPath, workspaceProject.ContextPath)
		if err != nil {
			return DeploymentVersionSuggestionView{}, err
		}
		sourceVersion, sourceName = suggestion.Version, suggestion.Source
	}
	history, err := deployments.VersionHistory(ctx, target.ID)
	if err != nil {
		return DeploymentVersionSuggestionView{}, err
	}
	view := DeploymentVersionSuggestionView{Version: deployment.SuggestVersion(sourceVersion, history), Source: sourceName, Detail: "根据项目版本与全部发布记录自动建议下一可用版本；不修改源码版本", UsedVersions: []string{}}
	for _, r := range history {
		view.UsedVersions = append(view.UsedVersions, r.Version)
		if view.CurrentVersion == "" && r.Status == deployment.ReleaseSucceeded {
			view.CurrentVersion = r.Version
		}
	}
	return view, nil
}

func (s *SystemService) PublishDeployment(input DeploymentReleaseInput) (JobView, error) {
	if err := s.ensureSharedPublicationReady(); err != nil {
		return JobView{}, err
	}
	return s.publishDeployment(input, "")
}

func (s *SystemService) publishDeployment(input DeploymentReleaseInput, retrySourceID string) (JobView, error) {
	store, err := s.deploymentStore()
	if err != nil {
		return JobView{}, err
	}
	registries, err := s.registryStore()
	if err != nil {
		return JobView{}, err
	}
	s.mu.RLock()
	runner := s.runner
	s.mu.RUnlock()
	if runner == nil {
		return JobView{}, errors.New("job runner is not ready")
	}
	input.Version = strings.TrimSpace(input.Version)
	if input.Version == "" {
		input.Version = time.Now().UTC().Format("20060102-150405")
	}
	if !releaseVersionPattern.MatchString(input.Version) {
		return JobView{}, errors.New("版本只能包含字母、数字、点、短横线和下划线")
	}
	ctx, cancel := s.credentialTimeout(125 * time.Second)
	defer cancel()
	target, err := store.Get(ctx, input.DeploymentID)
	if err != nil {
		return JobView{}, err
	}
	if input.ExpectedEnvironment != "" && target.Environment != input.ExpectedEnvironment {
		return JobView{}, errors.New("部署环境已变更，请关闭发布窗口后重新选择目标")
	}
	if target.BuildMode == deployment.BuildRemote {
		status, statusErr := s.GetSharedWorkspaceStatus()
		if statusErr != nil || status.Mode != "shared" {
			return JobView{}, errors.New("远端构建需要已连接的 iDeploy 共享服务")
		}
		projects, projectErr := s.projectStore()
		if projectErr != nil {
			return JobView{}, projectErr
		}
		projectValue, projectErr := projects.Get(ctx, target.ProjectID)
		if projectErr != nil {
			return JobView{}, projectErr
		}
		if projectValue.SourceKind != project.SourceGit || target.WorkloadKind == "compose" && projectValue.ComposePath == "" {
			return JobView{}, errors.New("远端构建需要 Git 来源，Compose 部署还需要配置 Compose 文件")
		}
		if err := s.checkRemoteBuildWorker(ctx, status.ServerID, target.WorkloadKind == "compose"); err != nil {
			return JobView{}, err
		}
	}
	if target.WorkloadName == "" {
		return JobView{}, errors.New("请先完成部署目标配置")
	}
	paths, err := s.domainStore()
	if err != nil {
		return JobView{}, err
	}
	intent := domain.PublishPath{DeploymentID: target.ID, FQDN: strings.ToLower(strings.TrimSpace(input.FQDN)), PathPrefix: input.PathPrefix, ServiceName: strings.TrimSpace(input.ServiceName), ContainerPort: input.ContainerPort}
	intent.PathPrefix, err = domain.NormalizeSharedPath(intent.PathPrefix)
	if err != nil {
		return JobView{}, err
	}
	ingress, err := paths.GetInternalIngress(ctx, intent.FQDN)
	if err != nil || ingress.Status != "ready" || ingress.ServerID != target.ServerID {
		return JobView{}, errors.New("请先在设置中完成此服务器的内部 HTTPS 入口配置")
	}
	if intent.ContainerPort < 1 || intent.ContainerPort > 65535 {
		return JobView{}, errors.New("请选择有效的应用容器端口")
	}
	history, err := store.VersionHistory(ctx, target.ID)
	if err != nil {
		return JobView{}, err
	}
	var versionErr error
	if retrySourceID != "" {
		versionErr = deployment.ValidateRetryVersion(input.Version, history)
	} else {
		versionErr = deployment.ValidateNewVersion(input.Version, history)
	}
	if versionErr != nil {
		return JobView{}, versionErr
	}
	servers, err := s.serverStore()
	if err != nil {
		return JobView{}, err
	}
	host, err := servers.Get(ctx, target.ServerID)
	if err != nil {
		return JobView{}, err
	}
	probeContext, probeCancel := context.WithTimeout(ctx, 15*time.Second)
	_, err = s.verifyDeploymentServer(probeContext, host)
	probeCancel()
	if err != nil {
		return JobView{}, err
	}
	if err := s.checkDeploymentDatabase(ctx, target, host); err != nil {
		return JobView{}, err
	}
	observedIngress, err := s.inspectInternalIngress(ctx, intent.FQDN)
	if err != nil {
		return JobView{}, err
	}
	if observedIngress.Status != "ready" {
		return JobView{}, fmt.Errorf("内部 HTTPS 入口未通过实际检查：%s", observedIngress.Detail)
	}
	if err := s.validateDeploymentPortAvailability(ctx, target, host); err != nil {
		return JobView{}, err
	}
	policy, err := store.RuntimePolicy(ctx, target.ID)
	if err != nil {
		return JobView{}, err
	}
	if input.ExpectedPolicyRevision != nil && *input.ExpectedPolicyRevision != policy.Revision {
		return JobView{}, deployment.ErrRuntimePolicyConflict
	}
	if err := s.verifySharedRuntimePolicy(ctx, target, policy); err != nil {
		return JobView{}, err
	}
	if policy.Mode == deployment.RuntimeEnforce {
		remote := server.NewRemote()
		containers, err := remote.ListContainers(ctx, host)
		if err != nil {
			return JobView{}, err
		}
		if err := runtimeCheckFailure(checkRuntimeBaseline(ctx, remote, host, target, policy, containers)); err != nil {
			return JobView{}, err
		}
	}
	if strings.TrimSpace(input.RegistryID) == "" {
		return JobView{}, errors.New("请选择镜像仓库")
	}
	registryValue, err := registries.Get(ctx, input.RegistryID)
	if err != nil {
		return JobView{}, err
	}
	if target.BuildMode != deployment.BuildRemote && registryValue.Status != registry.StatusHealthy {
		return JobView{}, errors.New("镜像仓库尚未通过 Docker 登录测试")
	}
	if _, err := s.registryPasswordForRelease(ctx, registryValue, target.BuildMode == deployment.BuildRemote); err != nil {
		return JobView{}, err
	}
	if target.WorkloadKind == "container" {
		projects, err := s.projectStore()
		if err != nil {
			return JobView{}, err
		}
		projectValue, err := projects.Get(ctx, target.ProjectID)
		if err != nil {
			return JobView{}, err
		}
		if err := validateImageRepositoryForRegistry(projectValue.ImageRepository, registryValue); err != nil {
			return JobView{}, err
		}
	}
	if err := paths.ReservePublishPath(ctx, intent); err != nil {
		return JobView{}, err
	}
	release, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: target.ID, RegistryID: input.RegistryID, Action: "deploy", Version: input.Version, AllowRetry: retrySourceID != "", PolicySourceID: retrySourceID, ExpectedPolicyRevision: input.ExpectedPolicyRevision, BuildMode: target.BuildMode,
	})
	if err != nil {
		return JobView{}, err
	}
	if err := paths.SaveReleasePathIntent(ctx, release.ID, intent); err != nil {
		_ = store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
		return JobView{}, err
	}
	payload, err := json.Marshal(deploymentReleaseJob{
		ReleaseID: release.ID, Environment: target.Environment,
	})
	if err != nil {
		return JobView{}, err
	}
	queued, err := runner.Enqueue(ctx, job.NewJob{Type: "deployment.release", LockKey: "server:" + target.ServerID, Payload: string(payload), ReleaseID: release.ID, ControlRequestID: input.controlRequestID})
	if err != nil {
		_ = store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
		return JobView{}, err
	}
	return toJobView(queued), nil
}

func (s *SystemService) validateDeploymentPortAvailability(ctx context.Context, target deployment.Target, host server.Connection) error {
	if target.WorkloadKind != "container" {
		return nil
	}
	ports := target.ContainerPorts
	projects, err := s.projectStore()
	if err != nil {
		return err
	}
	projectValue, err := projects.Get(ctx, target.ProjectID)
	if err != nil {
		return err
	}
	if projectValue.SourceKind == project.SourceLocal {
		if resolved, resolveErr := project.ResolveContainerPorts(projectValue.LocalPath, projectValue.ContextPath, projectValue.DockerfilePath, ports); resolveErr == nil {
			ports = resolved
		}
	}
	requested := requestedHostPorts(ports)
	if len(requested) == 0 {
		return nil
	}
	containers, err := server.NewRemote().ListContainers(ctx, host)
	if err != nil {
		return fmt.Errorf("发布前无法检查远程端口: %w", err)
	}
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
	if len(conflicts) == 0 {
		return nil
	}
	suggestions := suggestAvailablePorts(requested, used)
	return fmt.Errorf("发布前端口检查失败：%s；建议主机端口：%v", strings.Join(conflicts, "；"), suggestions)
}

func (s *SystemService) RetryRelease(releaseID string) (JobView, error) {
	if err := s.ensureSharedPublicationReady(); err != nil {
		return JobView{}, err
	}
	store, err := s.deploymentStore()
	if err != nil {
		return JobView{}, err
	}
	s.mu.RLock()
	runner := s.runner
	s.mu.RUnlock()
	if runner == nil {
		return JobView{}, errors.New("job runner is not ready")
	}
	ctx, cancel := s.credentialTimeout(25 * time.Second)
	defer cancel()
	source, err := store.GetRelease(ctx, strings.TrimSpace(releaseID))
	if err != nil {
		return JobView{}, err
	}
	if source.Action != "deploy" || (source.Status != deployment.ReleaseFailed && source.Status != deployment.ReleaseCanceled) {
		return JobView{}, errors.New("只能重试失败或取消的普通发布记录")
	}
	if source.RegistryID == "" {
		return JobView{}, errors.New("失败记录缺少镜像仓库，无法重试")
	}
	if source.BuildMode == deployment.BuildRemote && (source.RemoteJobID != "" || (source.JobID != "" && source.DeliveryCommit != "")) && source.ImageRef == "" {
		source, err = s.recoverRemoteReleaseArtifact(ctx, store, source)
		if err != nil {
			return JobView{}, err
		}
	}
	if source.PromotedFromID != "" && source.ImageRef == "" {
		return JobView{}, errors.New("该正式发布未保存制品，请从部署页重新发布开发版本")
	}
	if strings.HasPrefix(source.ImageRef, "compose:") && source.Manifest == "" {
		return JobView{}, errors.New("此版本的镜像已推送，但缺少可部署的 Compose 快照，请修正运行配置后使用新版本发布")
	}
	if source.ImageRef == "" && source.Manifest == "" {
		paths, err := s.domainStore()
		if err != nil {
			return JobView{}, err
		}
		intent, err := paths.GetReleasePathIntent(ctx, source.ID)
		if err != nil {
			return JobView{}, errors.New("失败发布记录缺少应用路径，请在发布页面重新创建发布")
		}
		return s.publishDeployment(DeploymentReleaseInput{
			DeploymentID: source.DeploymentID, RegistryID: source.RegistryID, Version: source.Version,
			FQDN: intent.FQDN, PathPrefix: intent.PathPrefix, ServiceName: intent.ServiceName, ContainerPort: intent.ContainerPort,
		}, source.ID)
	}
	if err := validateRollbackArtifact(source.ImageRef, source.Manifest); err != nil {
		return JobView{}, fmt.Errorf("失败记录的已推送制品不可恢复: %w", err)
	}
	target, err := store.Get(ctx, source.DeploymentID)
	if err != nil {
		return JobView{}, err
	}
	servers, err := s.serverStore()
	if err != nil {
		return JobView{}, err
	}
	host, err := servers.Get(ctx, target.ServerID)
	if err != nil {
		return JobView{}, err
	}
	probeContext, probeCancel := s.credentialTimeout(15 * time.Second)
	host, err = s.verifyDeploymentServer(probeContext, host)
	probeCancel()
	if err != nil {
		return JobView{}, err
	}
	if err := s.validateDeploymentPortAvailability(ctx, target, host); err != nil {
		return JobView{}, err
	}
	paths, err := s.domainStore()
	if err != nil {
		return JobView{}, err
	}
	intent, err := paths.GetReleasePathIntent(ctx, source.ID)
	if err != nil {
		return JobView{}, errors.New("失败发布记录缺少应用路径，请重新创建发布")
	}
	ingress, err := paths.GetInternalIngress(ctx, intent.FQDN)
	if err != nil || ingress.Status != "ready" || ingress.ServerID != target.ServerID {
		return JobView{}, errors.New("请先在设置中恢复此服务器的内部 HTTPS 入口")
	}
	if err := paths.ReservePublishPath(ctx, intent); err != nil {
		return JobView{}, err
	}
	release, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: source.DeploymentID, RegistryID: source.RegistryID, Action: "deploy", Version: source.Version,
		ImageRef: source.ImageRef, Manifest: source.Manifest, RollbackToID: source.ID, AllowResume: true, BuildMode: source.BuildMode, PromotedFromID: source.PromotedFromID,
	})
	if err != nil {
		return JobView{}, err
	}
	if err := paths.SaveReleasePathIntent(ctx, release.ID, intent); err != nil {
		_ = store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
		return JobView{}, err
	}
	payload, err := json.Marshal(deploymentReleaseJob{
		ReleaseID: release.ID, SourceID: source.ID, Environment: target.Environment,
	})
	if err != nil {
		return JobView{}, err
	}
	queued, err := runner.Enqueue(ctx, job.NewJob{Type: "deployment.resume", LockKey: "server:" + target.ServerID, Payload: string(payload), ReleaseID: release.ID})
	if err != nil {
		_ = store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
		return JobView{}, err
	}
	return toJobView(queued), nil
}

func (s *SystemService) verifyDeploymentServer(ctx context.Context, connection server.Connection) (server.Connection, error) {
	result := server.NewRemote().Probe(ctx, connection)
	servers, err := s.serverStore()
	if err != nil {
		return connection, err
	}
	updateContext, cancel := s.credentialTimeout(3 * time.Second)
	defer cancel()
	updated, err := servers.UpdateProbe(updateContext, connection.ID, result.Status, result.Detail)
	if err != nil {
		return connection, err
	}
	s.emitServerView(toServerView(updated))
	if result.Status != server.StatusHealthy {
		return updated, fmt.Errorf("目标服务器发布前检查失败：%s", result.Detail)
	}
	return updated, nil
}

func (s *SystemService) RollbackDeployment(deploymentID, sourceReleaseID string) (JobView, error) {
	if err := s.ensureSharedPublicationReady(); err != nil {
		return JobView{}, err
	}
	store, err := s.deploymentStore()
	if err != nil {
		return JobView{}, err
	}
	s.mu.RLock()
	runner := s.runner
	s.mu.RUnlock()
	if runner == nil {
		return JobView{}, errors.New("job runner is not ready")
	}
	ctx, cancel := s.credentialTimeout(4 * time.Second)
	defer cancel()
	target, err := store.Get(ctx, deploymentID)
	if err != nil {
		return JobView{}, err
	}
	source, err := store.GetRelease(ctx, sourceReleaseID)
	if err != nil {
		return JobView{}, err
	}
	if source.DeploymentID != deploymentID || source.Status != deployment.ReleaseSucceeded {
		return JobView{}, errors.New("只能回滚到当前部署目标的成功版本")
	}
	if err := validateRollbackArtifact(source.ImageRef, source.Manifest); err != nil {
		return JobView{}, err
	}
	release, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: deploymentID, RegistryID: source.RegistryID, Action: "rollback", Version: source.Version,
		ImageRef: source.ImageRef, Manifest: source.Manifest, RollbackToID: source.ID, PromotedFromID: source.PromotedFromID,
	})
	if err != nil {
		return JobView{}, err
	}
	payload, err := json.Marshal(deploymentReleaseJob{
		ReleaseID: release.ID, SourceID: source.ID, Environment: target.Environment,
	})
	if err != nil {
		return JobView{}, err
	}
	queued, err := runner.Enqueue(ctx, job.NewJob{Type: "deployment.rollback", LockKey: "server:" + target.ServerID, Payload: string(payload), ReleaseID: release.ID})
	if err != nil {
		_ = store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
		return JobView{}, err
	}
	return toJobView(queued), nil
}

func (s *SystemService) OperateDeployment(id, action string) (JobView, error) {
	if action != "start" && action != "stop" && action != "restart" {
		return JobView{}, errors.New("不支持的部署操作")
	}
	store, err := s.deploymentStore()
	if err != nil {
		return JobView{}, err
	}
	ctx, cancel := s.credentialTimeout(3 * time.Second)
	defer cancel()
	target, err := store.Get(ctx, id)
	if err != nil {
		return JobView{}, err
	}
	if target.WorkloadName == "" {
		return JobView{}, errors.New("请先绑定明确的远端工作负载")
	}
	return s.enqueueServerJob(target.ServerID, "deployment.operation", deploymentOperationJob{
		ID: id, Action: action, Environment: target.Environment,
	})
}

func (s *SystemService) deploymentOperationHandler(ctx context.Context, task job.Job, reporter job.Reporter) error {
	var p deploymentOperationJob
	if err := json.Unmarshal([]byte(task.Payload), &p); err != nil {
		return err
	}
	if p.Action != "start" && p.Action != "stop" && p.Action != "restart" {
		return errors.New("invalid operation")
	}
	store, err := s.deploymentStore()
	if err != nil {
		return err
	}
	target, err := store.Get(ctx, p.ID)
	if err != nil {
		return err
	}
	if err := checkDeploymentJobTarget(task, target, p.Environment); err != nil {
		return err
	}
	hosts, err := s.serverStore()
	if err != nil {
		return err
	}
	host, err := hosts.Get(ctx, target.ServerID)
	if err != nil {
		return err
	}
	remote := server.NewRemote()
	reporter.Progress(10, "正在重新核对远端工作负载")
	all, err := remote.ListContainers(ctx, host)
	if err != nil {
		return err
	}
	selected := deployment.Match(target, all)
	if len(selected) == 0 {
		return errors.New("远端工作负载不存在，请刷新并检查绑定")
	}
	if p.Action == "restart" && target.WorkloadKind == "container" {
		ctx, releaseLease, err := s.leaseSharedPublication(ctx, target.ServerID, task.ID)
		if err != nil {
			return err
		}
		defer releaseLease()
		return s.recreateDeploymentContainer(ctx, store, target, host, task.ID, selected, reporter, remote)
	}
	if p.Action != "restart" {
		desired := "running"
		if p.Action == "stop" {
			desired = "stopped"
		}
		if err := store.SetDesired(ctx, target.ID, desired); err != nil {
			return err
		}
	}
	var failures []error
	for i, c := range selected {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		reporter.Progress(15+i*65/len(selected), fmt.Sprintf("%s · %s", p.Action, c.Name))
		if err := remote.ControlContainer(ctx, host, target.ServerID, server.AgentStageID(task.ID, "container."+p.Action+":"+c.ID), p.Action, c.ID); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", c.Name, err))
		}
	}
	// Reconcile even after cancellation; interrupted SSH is not proof of rollback.
	verify, cancel := s.credentialTimeout(15 * time.Second)
	defer cancel()
	observed, err := remote.ListContainers(verify, host)
	if err != nil {
		failures = append(failures, fmt.Errorf("操作后状态核对失败: %w", err))
	} else {
		if err := store.SaveSnapshot(verify, host.ID, observed); err != nil {
			failures = append(failures, err)
		}
		actual := deployment.Match(target, observed)
		if len(actual) != len(selected) {
			failures = append(failures, errors.New("操作期间工作负载成员发生变化，请重新检查"))
		}
		for _, c := range actual {
			if p.Action == "stop" && c.State != "exited" && c.State != "created" || p.Action != "stop" && (c.State != "running" || c.Health == "unhealthy") {
				failures = append(failures, fmt.Errorf("%s 未达到目标状态（%s / %s）", c.Name, c.State, c.Health))
			}
		}
	}
	reporter.Progress(95, "已核对远端状态；未配置健康检查的服务仅验证运行状态")
	return errors.Join(failures...)
}

func (s *SystemService) recreateDeploymentContainer(ctx context.Context, store *deployment.Store, target deployment.Target, host server.Connection, jobID string, selected []server.Container, reporter job.Reporter, remote *server.Remote) error {
	if len(selected) != 1 {
		return errors.New("单容器部署匹配到多个远端容器，无法安全重建")
	}
	currentTarget, environment, err := s.resolveDeploymentEnvironmentRevision(ctx, store, target.ID)
	if err != nil {
		return err
	}
	target = currentTarget
	serviceConfiguration, err := s.resolveServiceBindings(ctx, target)
	if err != nil {
		return err
	}
	if err := mergeServiceVariables(environment, serviceConfiguration.Variables); err != nil {
		return err
	}
	if err := s.probeServiceConfiguration(ctx, target, host, serviceConfiguration); err != nil {
		return err
	}
	policy, err := store.RuntimePolicy(ctx, target.ID)
	if err != nil {
		return err
	}
	if err := s.verifySharedRuntimePolicy(ctx, target, policy); err != nil {
		return err
	}
	if policy.Mode == deployment.RuntimeEnforce {
		if err := runtimeCheckFailure(checkRuntimeBaseline(ctx, remote, host, target, policy, selected)); err != nil {
			return err
		}
	}
	mounts, err := singleContainerMounts(ctx, remote, host, target, policy, selected)
	if err != nil {
		return err
	}
	image := selected[0].Image
	labels := map[string]string{"com.ideploy.environment-revision": fmt.Sprint(target.EnvironmentRevision)}
	if release, releaseErr := store.LatestSucceededRelease(ctx, target.ID); releaseErr == nil {
		if tagged, tagErr := runtimeTaggedImageReference(release.ImageRef, release.ArtifactTag()); tagErr == nil {
			image = tagged
		}
		labels["com.ideploy.pinned-image"] = release.ImageRef
		labels["com.ideploy.release-id"] = release.ID
		labels["com.ideploy.version"] = release.Version
		basePath, pathErr := s.releaseBasePath(ctx, release)
		if pathErr != nil {
			return pathErr
		}
		if basePath != "" {
			environment["IDEPLOY_BASE_PATH"] = basePath
		}
	}
	reporter.Progress(20, fmt.Sprintf("正在使用原镜像重建容器并注入 %d 个环境变量", len(environment)))
	replacement, err := remote.DeployContainerWithAgent(ctx, host, target.ServerID, jobID, target.WorkloadName, image, target.RestartPolicy, target.ContainerPorts, labels, environment, mounts...)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(90 * time.Second)
	lastDetail := "尚未发现重建后的容器"
verify:
	for {
		containers, inspectErr := remote.ListContainers(ctx, host)
		if inspectErr != nil {
			lastDetail = inspectErr.Error()
		} else {
			matched := deployment.Match(target, containers)
			if len(matched) == 1 && matched[0].State == "running" && matched[0].Health != "unhealthy" && matched[0].Health != "starting" {
				if policy.Mode == deployment.RuntimeEnforce {
					details, err := inspectBoundContainers(ctx, remote, host, target, matched)
					if err == nil {
						checks := inspectRuntimePolicy(ctx, remote, host, policy, details)
						if reference := labels["com.ideploy.pinned-image"]; reference != "" {
							checks = append(checks, inspectReleaseImages(ctx, remote, host, details, map[string]string{"": reference})...)
						}
						err = runtimeCheckFailure(checks)
					}
					if err != nil {
						lastDetail = err.Error()
						break verify
					}
				}
				if len(serviceConfiguration.Checks) > 0 {
					if err := verifyServiceNetworks(ctx, serviceConfiguration, target, host, ""); err != nil {
						lastDetail = err.Error()
						break verify
					}
				}
				if err := remote.CommitContainerReplacementWithAgent(ctx, host, target.ServerID, jobID, replacement); err != nil {
					return fmt.Errorf("新容器已运行，但清理旧容器失败: %w", err)
				}
				if err := store.MarkEnvironmentApplied(ctx, target.ID, target.EnvironmentRevision); err != nil {
					return fmt.Errorf("新容器已运行，但记录环境配置应用状态失败: %w", err)
				}
				reporter.Progress(95, "容器已重建并应用最新运行配置")
				return nil
			}
			if len(matched) == 1 {
				lastDetail = matched[0].State + " / " + matched[0].Health
			}
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			lastDetail = ctx.Err().Error()
			break
		case <-time.After(3 * time.Second):
		}
		if ctx.Err() != nil {
			break
		}
	}
	restoreContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 75*time.Second)
	defer cancel()
	if restoreErr := remote.RollbackContainerReplacementWithAgent(restoreContext, host, target.ServerID, jobID, replacement); restoreErr != nil {
		return errors.Join(fmt.Errorf("重建后健康检查失败: %s", lastDetail), fmt.Errorf("恢复上一容器失败: %w", restoreErr))
	}
	return fmt.Errorf("重建后健康检查失败: %s；已恢复上一容器", lastDetail)
}
