package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/job"
	"ideploy/internal/platform/environment"
	"ideploy/internal/project"
	"ideploy/internal/registry"
	"ideploy/internal/server"
)

type DeploymentPromotionView struct {
	Enabled            bool   `json:"enabled"`
	Reason             string `json:"reason,omitempty"`
	SourceReleaseID    string `json:"sourceReleaseId,omitempty"`
	SourceVersion      string `json:"sourceVersion,omitempty"`
	ProductionID       string `json:"productionId,omitempty"`
	ProductionRelease  string `json:"productionReleaseId,omitempty"`
	ProductionVersion  string `json:"productionVersion,omitempty"`
	ProductionServer   string `json:"productionServer,omitempty"`
	ProductionDatabase string `json:"productionDatabase,omitempty"`
	ProductionURL      string `json:"productionUrl,omitempty"`
	Configuration      string `json:"configuration,omitempty"`
}

type DeploymentPromotionInput struct {
	ProjectID         string `json:"projectId"`
	SourceReleaseID   string `json:"sourceReleaseId"`
	ProductionRelease string `json:"productionReleaseId"`
	Configuration     string `json:"configuration"`
	RequestID         string `json:"requestId,omitempty"`
}

type promotionCandidate struct {
	view           DeploymentPromotionView
	development    deployment.Target
	production     deployment.Target
	source         deployment.Release
	baseline       deployment.Release
	intent         domain.PublishPath
	policyRevision int64
	retry          bool
	resume         bool
}

type promotionJob struct {
	ReleaseID string                   `json:"releaseId"`
	Input     DeploymentPromotionInput `json:"input"`
}

func (s *SystemService) GetDeploymentPromotion(projectID string) (DeploymentPromotionView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	candidate, err := s.deploymentPromotion(ctx, projectID, "")
	return candidate.view, err
}

func (s *SystemService) PromoteDeployment(input DeploymentPromotionInput) (JobView, error) {
	ctx, cancel := s.credentialTimeout(25 * time.Second)
	defer cancel()
	if !controlRequestIDPattern.MatchString(input.RequestID) {
		return JobView{}, errors.New("正式发布需要有效的请求编号")
	}
	requestID := input.RequestID
	input.RequestID = ""
	response := executeIdempotentCLIRequest(ctx, s, cliRequest{
		Command: "deployment.promote", RequestID: requestID, Promotion: &input,
	})
	if !response.OK {
		return JobView{}, &cliCommandError{Code: response.Code, Message: response.Error}
	}
	var result JobView
	if err := json.Unmarshal(response.Data, &result); err != nil {
		return JobView{}, err
	}
	return result, nil
}

func (s *SystemService) deploymentPromotion(ctx context.Context, projectID, pendingReleaseID string) (promotionCandidate, error) {
	var candidate promotionCandidate
	store, err := s.deploymentStore()
	if err != nil {
		return candidate, err
	}
	targets, err := store.List(ctx)
	if err != nil {
		return candidate, err
	}
	for _, target := range targets {
		if target.ProjectID != projectID {
			continue
		}
		switch target.Environment {
		case environment.Test:
			candidate.development = target
		case environment.Production:
			candidate.production = target
		}
	}
	if candidate.development.ID == "" || candidate.production.ID == "" {
		candidate.view.Reason = "请先配置开发环境和正式环境"
		return candidate, nil
	}
	view := &candidate.view
	view.ProductionID = candidate.production.ID
	if candidate.development.WorkloadKind != candidate.production.WorkloadKind {
		view.Reason = "开发与正式环境的工作负载类型需要一致"
		return candidate, nil
	}
	candidate.source, err = store.LatestSucceededRelease(ctx, candidate.development.ID)
	if errors.Is(err, deployment.ErrNotFound) {
		view.Reason = "开发环境还没有成功发布的版本"
		return candidate, nil
	}
	if err != nil {
		return candidate, err
	}
	view.SourceReleaseID, view.SourceVersion = candidate.source.ID, candidate.source.Version
	if candidate.source.RegistryID == "" {
		view.Reason = "开发版本缺少制品仓库，请先发布新的开发版本"
		return candidate, nil
	}
	if _, err := releaseImageReferences(candidate.development, candidate.source.ImageRef, candidate.source.Manifest); err != nil {
		view.Reason = "开发版本缺少可复用的固定镜像，请先发布新的开发版本"
		return candidate, nil
	}
	candidate.baseline, err = store.LatestSucceededRelease(ctx, candidate.production.ID)
	if err != nil && !errors.Is(err, deployment.ErrNotFound) {
		return candidate, err
	}
	view.ProductionRelease, view.ProductionVersion = candidate.baseline.ID, candidate.baseline.Version
	if view.ProductionRelease != "" {
		order, comparable := deployment.CompareVersion(view.SourceVersion, view.ProductionVersion)
		if !comparable || order <= 0 {
			view.Reason = "开发版本必须是高于当前正式版本的语义版本"
			return candidate, nil
		}
	}
	history, err := store.VersionHistory(ctx, candidate.production.ID)
	if err != nil {
		return candidate, err
	}
	filtered := history[:0]
	for _, previous := range history {
		if previous.ID == pendingReleaseID {
			continue
		}
		filtered = append(filtered, previous)
	}
	candidate.retry, candidate.resume, err = validatePromotionHistory(candidate.source, filtered)
	if err != nil {
		view.Reason = err.Error()
		return candidate, nil
	}
	if candidate.production.WorkloadKind == "compose" && candidate.production.ComposeRuntimePath == "" {
		view.Reason = "请先在正式环境配置 Compose 运行文件"
		return candidate, nil
	}
	paths, err := s.domainStore()
	if err != nil {
		return candidate, err
	}
	candidate.intent, err = productionPublishPath(ctx, paths, candidate.production.ID)
	if errors.Is(err, domain.ErrNotFound) {
		view.Reason = "请先在正式环境保存 HTTPS 访问路径"
		return candidate, nil
	}
	if err != nil {
		return candidate, err
	}
	ingress, err := paths.GetInternalIngress(ctx, candidate.intent.FQDN)
	if err != nil || ingress.Status != "ready" || ingress.ServerID != candidate.production.ServerID {
		view.Reason = "正式服务器的 HTTPS 入口尚未就绪"
		return candidate, nil
	}
	sourcePath, err := s.releaseBasePath(ctx, candidate.source)
	if err != nil {
		return candidate, err
	}
	if sourcePath != candidate.intent.PathPrefix {
		view.Reason = "开发与正式环境的应用路径须一致，域名可以不同"
		return candidate, nil
	}
	if candidate.production.WorkloadKind == "container" &&
		!configuredContainerPortPublished(candidate.production.ContainerPorts, candidate.intent.ContainerPort) {
		view.Reason = "请在正式部署配置中映射 HTTPS 入口所用的容器端口"
		return candidate, nil
	}
	servers, err := s.serverStore()
	if err != nil {
		return candidate, err
	}
	host, err := servers.Get(ctx, candidate.production.ServerID)
	if err != nil {
		return candidate, err
	}
	policy, err := store.RuntimePolicy(ctx, candidate.production.ID)
	if err != nil {
		return candidate, err
	}
	candidate.policyRevision = policy.Revision
	view.ProductionServer = host.Name
	view.ProductionURL = "https://" + candidate.intent.FQDN + candidate.intent.PathPrefix
	databaseConfig := ""
	if candidate.production.DatabaseConnectionID != "" {
		database, err := s.deploymentDatabase(ctx, candidate.production)
		if err != nil {
			return candidate, err
		}
		view.ProductionDatabase = database.Name
		databaseConfig = fmt.Sprintf("%s:%d/%s", database.Host, database.Port, database.DatabaseName)
	}
	templateSignature := ""
	if candidate.production.WorkloadKind == "compose" {
		projects, err := s.projectStore()
		if err != nil {
			return candidate, err
		}
		projectValue, err := projects.Get(ctx, projectID)
		if err != nil {
			return candidate, err
		}
		if projectValue.SourceKind == project.SourceLocal {
			contents, err := readComposeRuntimeFile(projectValue.LocalPath, candidate.production.ComposeRuntimePath)
			if err != nil {
				view.Reason = err.Error()
				return candidate, nil
			}
			templateSignature = fmt.Sprintf("%x", sha256.Sum256(contents))
		} else {
			templateSignature = fmt.Sprintf("%s:%s:%s", projectValue.RepositoryURL, projectValue.RefKind, projectValue.RefValue)
		}
	}
	view.Configuration, err = promotionFingerprint(candidate, databaseConfig, templateSignature, host, ingress)
	if err != nil {
		return candidate, err
	}
	view.Enabled = true
	return candidate, nil
}

func validatePromotionHistory(source deployment.Release, history []deployment.Release) (retry, resume bool, err error) {
	for _, previous := range history {
		switch previous.Status {
		case deployment.ReleaseSucceeded, deployment.ReleaseFailed, deployment.ReleaseCanceled:
		default:
			return false, false, errors.New("正式环境有尚未结束的发布")
		}
		order, comparable := deployment.CompareVersion(source.Version, previous.Version)
		if source.Version != previous.Version && (!comparable || order != 0) {
			continue
		}
		if previous.PromotedFromID != source.ID || previous.Action != "deploy" ||
			(previous.Status != deployment.ReleaseFailed && previous.Status != deployment.ReleaseCanceled) {
			return false, false, deployment.ValidateNewVersion(source.Version, history)
		}
		retry = true
		resume = resume || previous.ImageRef != "" || previous.Manifest != ""
	}
	switch {
	case resume:
		return false, true, deployment.ValidateResumeVersion(source.Version, history)
	case retry:
		return true, false, deployment.ValidateRetryVersion(source.Version, history)
	default:
		return false, false, deployment.ValidateNewVersion(source.Version, history)
	}
}

func productionPublishPath(ctx context.Context, store *domain.Store, id string) (domain.PublishPath, error) {
	routes, err := store.ListPathRoutes(ctx)
	if err != nil {
		return domain.PublishPath{}, err
	}
	var draft, active []domain.PathRoute
	for _, route := range routes {
		if route.DeploymentID != id {
			continue
		}
		switch route.Status {
		case "active":
			active = append(active, route)
		case "draft":
			draft = append(draft, route)
		case "applying", "removing":
			return domain.PublishPath{}, errors.New("正式环境的访问路径正在变更")
		}
	}
	asIntent := func(route domain.PathRoute) domain.PublishPath {
		return domain.PublishPath{DeploymentID: id, FQDN: route.FQDN, PathPrefix: route.PathPrefix, ServiceName: route.ServiceName, ContainerPort: route.ContainerPort}
	}
	if len(active) == 1 {
		return asIntent(active[0]), nil
	}
	if len(active) > 1 {
		return domain.PublishPath{}, errors.New("正式环境存在多个生效路径，请明确唯一发布路径")
	}
	if len(draft) == 1 {
		return asIntent(draft[0]), nil
	}
	if len(draft) > 1 {
		return domain.PublishPath{}, errors.New("正式环境存在多个路径草稿，请保留唯一发布路径")
	}
	return store.GetDeploymentPublishPath(ctx, id)
}

func promotionFingerprint(candidate promotionCandidate, database, template string, host server.Connection, ingress domain.InternalIngress) (string, error) {
	data, err := json.Marshal(struct {
		Target   deployment.Target
		Route    domain.PublishPath
		Policy   int64
		Database string
		Template string
		Host     string
		Port     int
		User     string
		Ingress  domain.InternalIngress
	}{candidate.production, candidate.intent, candidate.policyRevision, database, template, host.Host, host.Port, host.SSHUser, ingress})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (candidate promotionCandidate) verify(input DeploymentPromotionInput) error {
	if !candidate.view.Enabled {
		return errors.New(candidate.view.Reason)
	}
	if input.SourceReleaseID != candidate.source.ID || input.ProductionRelease != candidate.baseline.ID ||
		input.Configuration != candidate.view.Configuration {
		return errors.New("开发版本、正式版本或部署配置已变化，请重新确认")
	}
	return nil
}

func (s *SystemService) submitDeploymentPromotion(ctx context.Context, input DeploymentPromotionInput, requestID string) (JobView, error) {
	if err := s.ensureSharedPublicationReady(); err != nil {
		return JobView{}, err
	}
	candidate, err := s.deploymentPromotion(ctx, input.ProjectID, "")
	if err != nil {
		return JobView{}, err
	}
	if err := candidate.verify(input); err != nil {
		return JobView{}, err
	}
	store, err := s.deploymentStore()
	if err != nil {
		return JobView{}, err
	}
	paths, err := s.domainStore()
	if err != nil {
		return JobView{}, err
	}
	s.mu.RLock()
	runner := s.runner
	s.mu.RUnlock()
	if runner == nil {
		return JobView{}, errors.New("发布任务服务尚未就绪")
	}
	if err := paths.ReservePublishPath(ctx, candidate.intent); err != nil {
		return JobView{}, err
	}
	release, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: candidate.production.ID, RegistryID: candidate.source.RegistryID,
		Version: candidate.source.Version, PromotedFromID: candidate.source.ID,
		SourceRevision: candidate.source.SourceRevision, AllowRetry: candidate.retry, AllowResume: candidate.resume,
		ExpectedPolicyRevision: &candidate.policyRevision,
	})
	if err != nil {
		return JobView{}, err
	}
	if err = paths.SaveReleasePathIntent(ctx, release.ID, candidate.intent); err == nil {
		var payload []byte
		payload, err = json.Marshal(promotionJob{ReleaseID: release.ID, Input: input})
		if err == nil {
			var queued job.Job
			queued, err = runner.Enqueue(ctx, job.NewJob{Type: "deployment.promote", LockKey: "server:" + candidate.production.ServerID, Payload: string(payload), ReleaseID: release.ID, ControlRequestID: requestID})
			if err == nil {
				return toJobView(queued), nil
			}
		}
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = store.UpdateRelease(finishCtx, release.ID, deployment.ReleaseFailed, err.Error(), "", "", "")
	return JobView{}, err
}

func (s *SystemService) deploymentPromotionHandler(ctx context.Context, task job.Job, reporter job.Reporter) (result error) {
	var payload promotionJob
	if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil || payload.ReleaseID == "" {
		return errors.New("invalid promotion payload")
	}
	store, err := s.deploymentStore()
	if err != nil {
		return err
	}
	defer func() {
		if result == nil {
			return
		}
		status := deployment.ReleaseFailed
		finishCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if jobs, _, _, err := s.readyState(); err == nil {
			if latest, err := jobs.Get(finishCtx, task.ID); err == nil && latest.CancelRequested {
				status = deployment.ReleaseCanceled
				result = errors.Join(context.Canceled, result)
			}
		}
		if status != deployment.ReleaseCanceled && errors.Is(result, context.Canceled) {
			result = fmt.Errorf("正式发布中断: %v", result)
		}
		_ = store.UpdateRelease(finishCtx, payload.ReleaseID, status, result.Error(), "", "", "")
	}()
	candidate, err := s.deploymentPromotion(ctx, payload.Input.ProjectID, payload.ReleaseID)
	if err != nil {
		return err
	}
	if err := candidate.verify(payload.Input); err != nil {
		return err
	}
	target := candidate.production
	if err := checkDeploymentJobTarget(task, target, environment.Production); err != nil {
		return err
	}
	ctx, releaseLease, err := s.leaseSharedPublication(ctx, target.ServerID, task.ID)
	if err != nil {
		return err
	}
	defer releaseLease()
	release, err := store.GetRelease(ctx, payload.ReleaseID)
	if err != nil {
		return err
	}
	if release.DeploymentID != target.ID || release.PromotedFromID != candidate.source.ID {
		return errors.New("正式发布记录与已确认目标不一致")
	}
	reporter.Progress(10, "正在核对开发制品与正式服务器")
	if err := s.validateReleasePathReady(ctx, release.ID, target.ServerID); err != nil {
		return err
	}
	servers, err := s.serverStore()
	if err != nil {
		return err
	}
	host, err := servers.Get(ctx, target.ServerID)
	if err != nil {
		return err
	}
	if _, err := s.verifyDeploymentServer(ctx, host); err != nil {
		return err
	}
	if err := s.checkDeploymentDatabase(ctx, target, host); err != nil {
		return err
	}
	if err := s.prepareServiceRelease(ctx, target, host, release.ID, ""); err != nil {
		return err
	}
	if err := s.validateDeploymentPortAvailability(ctx, target, host); err != nil {
		return err
	}
	remote := server.NewRemote()
	developmentHost, err := servers.Get(ctx, candidate.development.ServerID)
	if err != nil {
		return err
	}
	images, err := verifyPromotionRuntime(ctx, remote, developmentHost, candidate.development, candidate.source, true)
	if err != nil {
		return fmt.Errorf("开发环境运行版本校验失败: %w", err)
	}
	if _, err := verifyPromotionRuntime(ctx, remote, host, target, candidate.baseline, false); err != nil {
		return fmt.Errorf("正式环境现有工作负载校验失败: %w", err)
	}
	policy, err := publicationRuntimePolicy(ctx, store, target, release)
	if err != nil {
		return err
	}
	if err := s.verifySharedRuntimePolicy(ctx, target, policy); err != nil {
		return err
	}
	image, manifest := candidate.source.ImageRef, ""
	if target.WorkloadKind == "compose" {
		projects, err := s.projectStore()
		if err != nil {
			return err
		}
		value, err := projects.Get(ctx, target.ProjectID)
		if err != nil {
			return err
		}
		source, err := prepareReleaseSource(ctx, value, s.cacheDirectory(), reporter)
		if err != nil {
			return err
		}
		defer source.cleanup()
		manifest, err = s.renderComposeRuntime(ctx, target, source.root, candidate.source.ArtifactTag(), candidate.intent.PathPrefix, images, candidate.intent.ServiceName, candidate.intent.ContainerPort, release.ID)
		if err != nil {
			return err
		}
		image = "compose:" + target.WorkloadName + ":" + release.Version
	}
	current, err := s.deploymentPromotion(ctx, payload.Input.ProjectID, payload.ReleaseID)
	if err != nil {
		return err
	}
	if err := current.verify(payload.Input); err != nil {
		return err
	}
	if err := store.UpdateRelease(ctx, release.ID, deployment.ReleasePulling, "正在拉取开发环境已验证的制品", image, candidate.source.SourceRevision, manifest); err != nil {
		return err
	}
	reporter.Progress(40, "正在拉取正式服务器所需的固定镜像")
	if err := s.pullPromotionImages(ctx, remote, host, target, task.ID, release.RegistryID, images); err != nil {
		return err
	}
	current, err = s.deploymentPromotion(ctx, payload.Input.ProjectID, payload.ReleaseID)
	if err != nil {
		return err
	}
	if err := current.verify(payload.Input); err != nil {
		return err
	}
	if target.WorkloadKind == "compose" {
		return s.deployAndCheckCompose(ctx, store, release, target, host, task.ID, reporter, remote, image, candidate.source.SourceRevision, manifest, "正在发布正式 Compose 工作负载")
	}
	runtimeImage, err := runtimeTaggedImageReference(image, release.ArtifactTag())
	if err != nil {
		return err
	}
	if err := remote.TagImageWithAgent(ctx, host, target.ServerID, task.ID, image, runtimeImage); err != nil {
		return err
	}
	if err := store.UpdateRelease(ctx, release.ID, deployment.ReleaseDeploying, "正在更新正式容器", "", "", ""); err != nil {
		return err
	}
	return s.deployAndCheckContainer(ctx, store, release, target, host, task.ID, reporter, remote, image, runtimeImage, candidate.source.SourceRevision, "")
}

func verifyPromotionRuntime(ctx context.Context, remote *server.Remote, host server.Connection, target deployment.Target, release deployment.Release, requireHealthy bool) (map[string]string, error) {
	containers, err := remote.ListContainers(ctx, host)
	if err != nil {
		return nil, err
	}
	bound := deployment.Match(target, containers)
	if release.ID == "" {
		if len(bound) != 0 {
			return nil, errors.New("已有工作负载但没有可恢复的发布记录")
		}
		return nil, nil
	}
	references, err := releaseImageReferences(target, release.ImageRef, release.Manifest)
	if err != nil {
		return nil, err
	}
	if requireHealthy {
		if detail := releaseHealthIssue(bound); detail != "" {
			return nil, errors.New(detail)
		}
	}
	details, err := inspectBoundContainers(ctx, remote, host, target, bound)
	if err != nil {
		return nil, err
	}
	verified := map[string]bool{}
	for _, check := range inspectReleaseImages(ctx, remote, host, details, references) {
		if check.Status != "ok" {
			return nil, errors.New("实际运行镜像与成功发布的 Digest 不一致")
		}
		verified[check.Service] = true
	}
	if len(verified) != len(references) {
		return nil, errors.New("未找到全部已发布的服务")
	}
	return references, nil
}

func (s *SystemService) pullPromotionImages(ctx context.Context, remote *server.Remote, host server.Connection, target deployment.Target, jobID, registryID string, images map[string]string) error {
	registries, err := s.registryStore()
	if err != nil {
		return err
	}
	connection, err := registries.Get(ctx, registryID)
	if err != nil {
		return err
	}
	password, err := s.registryPasswordForRelease(ctx, connection, true)
	if err != nil {
		return err
	}
	if password != "" {
		if err := remote.LoginRegistry(ctx, host, registry.DockerHost(connection.Endpoint), connection.Username, password); err != nil {
			return errors.New("正式服务器登录制品仓库失败")
		}
	}
	platform, err := remote.DockerPlatform(ctx, host)
	if err != nil {
		return err
	}
	want, err := releasePlatform(platform)
	if err != nil {
		return err
	}
	unique := make(map[string]bool, len(images))
	for _, image := range images {
		unique[image] = true
	}
	sorted := make([]string, 0, len(unique))
	for image := range unique {
		sorted = append(sorted, image)
	}
	sort.Strings(sorted)
	for _, image := range sorted {
		if err := remote.PullImageWithAgent(ctx, host, target.ServerID, jobID, image); err != nil {
			return fmt.Errorf("正式服务器无法拉取固定镜像 %s: %w", image, err)
		}
		actual, err := remote.InspectLocalImagePlatform(ctx, host, image)
		if err != nil {
			return err
		}
		if platform, err := releasePlatform(actual); err != nil || platform != want {
			return fmt.Errorf("镜像平台 %s 与正式服务器 %s 不兼容", actual, want)
		}
	}
	return nil
}
