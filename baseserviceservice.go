package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ideploy/internal/baseservice"
	"ideploy/internal/baseservice/protocol"
	"ideploy/internal/databasebrowser"
	"ideploy/internal/deployment"
	"ideploy/internal/job"
	"ideploy/internal/server"
	"ideploy/internal/sharedworkspace"
)

type BaseServiceView struct {
	baseservice.Instance
	Accounts   []baseservice.Account   `json:"accounts"`
	References []baseservice.Reference `json:"references"`
}

type BaseServiceAccountInput struct {
	InstanceID string             `json:"instanceId"`
	Username   string             `json:"username"`
	Password   string             `json:"password,omitempty"`
	Access     baseservice.Access `json:"access"`
}

type BaseServiceOperationInput struct {
	InstanceID    string `json:"instanceId"`
	Action        string `json:"action"`
	ProbeServerID string `json:"probeServerId,omitempty"`
	InstallDocker bool   `json:"installDocker,omitempty"`
}

func (s *SystemService) baseServiceStore() (*baseservice.Store, error) {
	db, err := s.systemDatabase()
	if err != nil {
		return nil, err
	}
	return baseservice.NewStore(db), nil
}

func (s *SystemService) requireSharedServiceCatalog(ctx context.Context, kinds ...string) error {
	state, err := s.GetSharedWorkspaceStatus()
	if err != nil || state.Mode == "local" {
		return err
	}
	if state.Mode != "shared" {
		return errors.New("共享工作区迁移尚未完成")
	}
	client, err := s.sharedClient(ctx, state.ServerID)
	if err != nil {
		return err
	}
	info, err := client.Workspace(ctx)
	if err != nil {
		return err
	}
	required := sharedworkspace.ServiceCatalogAPIVersion
	for _, kind := range kinds {
		if baseservice.RegistrationOnly(kind) {
			required = sharedworkspace.ExtendedServiceCatalogAPIVersion
		}
	}
	if info.APIVersion < required {
		return errors.New("请先升级共享服务和工作区客户端，再使用基础服务")
	}
	return nil
}

func (s *SystemService) ListBaseServiceTemplates() []baseservice.Template {
	return baseservice.Templates()
}

func (s *SystemService) ListBaseServices() ([]baseservice.Instance, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return s.listBaseServices(ctx)
}

func (s *SystemService) listBaseServices(ctx context.Context) ([]baseservice.Instance, error) {
	store, err := s.baseServiceStore()
	if err != nil {
		return nil, err
	}
	list, err := store.List(ctx)
	if err != nil {
		return nil, err
	}
	databases, err := s.databaseStore()
	if err != nil {
		return nil, err
	}
	instances, err := databases.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	for _, value := range instances {
		list = append(list, baseServiceDatabase(value))
	}
	return list, nil
}

func baseServiceDatabase(value databasebrowser.Instance) baseservice.Instance {
	return baseservice.Instance{
		ID: value.ID, Status: value.Status, CreatedAt: value.CreatedAt,
		Config: baseservice.Config{
			Name: value.Name, Kind: string(value.Driver), Version: value.EngineVersion,
			Environment: value.Environment, Management: baseservice.Managed, BindIP: value.ListenIP,
			Nodes: []baseservice.Node{{ServerID: value.ServerID, Host: value.ListenIP, Port: value.Port}},
		},
	}
}

func (s *SystemService) GetBaseService(id string) (BaseServiceView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	store, err := s.baseServiceStore()
	if err != nil {
		return BaseServiceView{}, err
	}
	value, err := store.Get(ctx, id)
	if errors.Is(err, baseservice.ErrNotFound) {
		databases, storeErr := s.databaseStore()
		if storeErr != nil {
			return BaseServiceView{}, storeErr
		}
		instance, instanceErr := databases.GetInstance(ctx, id)
		if instanceErr != nil {
			return BaseServiceView{}, instanceErr
		}
		value, err = baseServiceDatabase(instance), nil
	}
	if err != nil {
		return BaseServiceView{}, err
	}
	accounts, err := store.Accounts(ctx, id)
	if err != nil {
		return BaseServiceView{}, err
	}
	references, err := store.References(ctx, id)
	return BaseServiceView{Instance: value, Accounts: accounts, References: references}, err
}

func (s *SystemService) CreateBaseService(input baseservice.Config) (baseservice.Instance, error) {
	ctx, cancel := s.credentialTimeout(18 * time.Second)
	defer cancel()
	if err := s.requireSharedServiceCatalog(ctx, input.Kind); err != nil {
		return baseservice.Instance{}, err
	}
	config, err := input.Validate()
	if err != nil {
		return baseservice.Instance{}, err
	}
	if config.Kind == baseservice.Nacos && config.Management == baseservice.Managed {
		if _, err := s.baseServiceDatabaseConfig(ctx, config); err != nil {
			return baseservice.Instance{}, err
		}
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return baseservice.Instance{}, err
	}
	id, err := baseservice.NewID()
	if err != nil {
		return baseservice.Instance{}, err
	}
	value := baseservice.Instance{ID: id, Config: config}
	if config.Management == baseservice.Managed {
		admin, ca, err := baseservice.NewAdmin(config.Kind, config.Nodes[0].Host)
		if err != nil {
			return baseservice.Instance{}, err
		}
		if config.Kind == baseservice.Kafka {
			random, _ := hex.DecodeString(id)
			value.ClusterID = base64.RawURLEncoding.EncodeToString(random)
			value.CAPEM = ca
		}
		body, err := json.Marshal(admin)
		if err != nil {
			return baseservice.Instance{}, err
		}
		value.CredentialRef = baseServiceAdminRef(id)
		if err := deployment.SaveEnvironmentSecret(ctx, value.CredentialRef, string(body)); err != nil {
			return baseservice.Instance{}, err
		}
	}
	if err := store.Create(ctx, value); err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		_ = deployment.DeleteEnvironmentSecret(cleanup, value.CredentialRef)
		return baseservice.Instance{}, err
	}
	return store.Get(ctx, id)
}

func (s *SystemService) UpdateBaseService(id string, input baseservice.Config) (baseservice.Instance, error) {
	ctx, cancel := s.credentialTimeout(12 * time.Second)
	defer cancel()
	store, err := s.baseServiceStore()
	if err != nil {
		return baseservice.Instance{}, err
	}
	current, err := store.Get(ctx, id)
	if err != nil {
		return baseservice.Instance{}, err
	}
	if err := s.requireSharedServiceCatalog(ctx, current.Kind); err != nil {
		return baseservice.Instance{}, err
	}
	config := current.Config
	config.Name = input.Name
	if current.Management == baseservice.Registered {
		config.Nodes, config.Version, config.CAPEM = input.Nodes, input.Version, input.CAPEM
	}
	config, err = config.Validate()
	if err != nil {
		return baseservice.Instance{}, err
	}
	if err := store.Update(ctx, id, config); err != nil {
		return baseservice.Instance{}, err
	}
	return store.Get(ctx, id)
}

func baseServiceAdminRef(id string) string {
	return deployment.EnvironmentSecretCredentialRef("service-admin-" + id)
}

func baseServiceAccountRef(id string) string {
	return deployment.EnvironmentSecretCredentialRef("service-account-" + id)
}

func (s *SystemService) AddBaseServiceAccount(input BaseServiceAccountInput) (baseservice.Account, error) {
	ctx, cancel := s.credentialTimeout(18 * time.Second)
	defer cancel()
	store, err := s.baseServiceStore()
	if err != nil {
		return baseservice.Account{}, err
	}
	instance, err := store.Get(ctx, input.InstanceID)
	if err != nil {
		return baseservice.Account{}, err
	}
	if err := s.requireSharedServiceCatalog(ctx, instance.Kind); err != nil {
		return baseservice.Account{}, err
	}
	username := strings.TrimSpace(input.Username)
	if err := baseservice.ValidateAccount(instance.Kind, instance.Management, username, input.Access); err != nil {
		return baseservice.Account{}, err
	}
	password := input.Password
	if password == "" && instance.Management == baseservice.Managed {
		password, err = baseservice.RandomSecret()
		if err != nil {
			return baseservice.Account{}, err
		}
	}
	if input.Access.Anonymous && password != "" {
		return baseservice.Account{}, errors.New("无认证连接不需要密码")
	}
	if (!input.Access.Anonymous && password == "") || len(password) > 1024 || (instance.Kind == baseservice.Nacos && instance.Management == baseservice.Managed && len(password) > 72) || strings.ContainsAny(password, "\r\n\x00") {
		return baseservice.Account{}, errors.New("请输入可以在容器运行时使用的账号密码")
	}
	id, err := baseservice.NewID()
	if err != nil {
		return baseservice.Account{}, err
	}
	account := baseservice.Account{ID: id, InstanceID: instance.ID, Username: username, Access: input.Access}
	if !input.Access.Anonymous {
		account.CredentialRef = baseServiceAccountRef(id)
		if err := deployment.SaveEnvironmentSecret(ctx, account.CredentialRef, password); err != nil {
			return baseservice.Account{}, err
		}
	}
	if err := store.CreateAccount(ctx, account); err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		cleanupEnvironmentSecrets(cleanup, []string{account.CredentialRef})
		return baseservice.Account{}, err
	}
	return account, nil
}

func (s *SystemService) DeleteBaseServiceConfiguration(id string) error {
	ctx, cancel := s.credentialTimeout(12 * time.Second)
	defer cancel()
	if err := s.requireSharedServiceCatalog(ctx); err != nil {
		return err
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return err
	}
	value, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	accounts, err := store.Accounts(ctx, id)
	if err != nil {
		return err
	}
	if err := store.Delete(ctx, id); err != nil {
		return err
	}
	credentials := []string{value.CredentialRef}
	for _, account := range accounts {
		credentials = append(credentials, account.CredentialRef)
	}
	cleanupEnvironmentSecrets(ctx, credentials)
	return nil
}

func (s *SystemService) InspectServerDocker(serverID string) (server.DockerEnvironment, error) {
	servers, err := s.serverStore()
	if err != nil {
		return server.DockerEnvironment{}, err
	}
	ctx, cancel := s.credentialTimeout(20 * time.Second)
	defer cancel()
	host, err := servers.Get(ctx, serverID)
	if err != nil {
		return server.DockerEnvironment{}, err
	}
	return server.NewRemote().InspectDockerEnvironment(ctx, host)
}

func (s *SystemService) InstallServerDocker(serverID string) (JobView, error) {
	if err := s.ensureSharedPublicationReady(); err != nil {
		return JobView{}, err
	}
	return s.enqueueServerJob(serverID, "server.docker.install", struct{}{})
}

func (s *SystemService) installServerDockerHandler(ctx context.Context, task job.Job, reporter job.Reporter) error {
	id := strings.TrimPrefix(task.LockKey, "server:")
	servers, err := s.serverStore()
	if err != nil {
		return err
	}
	host, err := servers.Get(ctx, id)
	if err != nil {
		return err
	}
	ctx, release, err := s.leaseSharedPublication(ctx, host.ID, task.ID)
	if err != nil {
		return err
	}
	defer release()
	reporter.Progress(20, "正在通过官方软件仓库准备 Docker 与 Compose")
	return server.NewRemote().InstallDockerEnvironment(ctx, host)
}

func (s *SystemService) RunBaseServiceOperation(input BaseServiceOperationInput) (JobView, error) {
	ctx, cancel := s.credentialTimeout(12 * time.Second)
	defer cancel()
	store, err := s.baseServiceStore()
	if err != nil {
		return JobView{}, err
	}
	instance, err := store.Get(ctx, input.InstanceID)
	if err != nil && !errors.Is(err, baseservice.ErrNotFound) {
		return JobView{}, err
	}
	if gateErr := s.requireSharedServiceCatalog(ctx, instance.Kind); gateErr != nil {
		return JobView{}, gateErr
	}
	if readyErr := s.ensureSharedPublicationReady(); readyErr != nil {
		return JobView{}, readyErr
	}
	if errors.Is(err, baseservice.ErrNotFound) {
		return s.queueManagedDatabaseServiceOperation(ctx, input)
	}
	if err := validateBaseServiceOperation(instance, input); err != nil {
		return JobView{}, err
	}
	hostID := input.ProbeServerID
	if instance.Management == baseservice.Managed || hostID == "" {
		hostID = instance.Nodes[0].ServerID
	}
	if hostID == "" {
		return JobView{}, errors.New("请选择运行连接检测的服务器")
	}
	return s.enqueueServerJob(hostID, "service.instance", input)
}

func validateBaseServiceOperation(instance baseservice.Instance, input BaseServiceOperationInput) error {
	if instance.Kind == baseservice.Postgres && instance.Management == baseservice.Registered {
		return errors.New("请在数据库页面测试已登记的 PostgreSQL 连接")
	}
	if len(instance.Nodes) == 0 {
		return errors.New("基础服务尚无可用节点")
	}
	switch input.Action {
	case "check":
		return nil
	case "deploy", "restart":
		if instance.Management == baseservice.Managed {
			return nil
		}
	}
	return errors.New("当前实例仅支持连接检测或所选操作无效")
}

func (s *SystemService) baseServiceHandler(ctx context.Context, task job.Job, reporter job.Reporter) (result error) {
	var input BaseServiceOperationInput
	if err := json.Unmarshal([]byte(task.Payload), &input); err != nil {
		return err
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return err
	}
	instance, err := store.Get(ctx, input.InstanceID)
	if err != nil {
		return err
	}
	if err := validateBaseServiceOperation(instance, input); err != nil {
		return err
	}
	hostID := strings.TrimPrefix(task.LockKey, "server:")
	if instance.Management == baseservice.Managed && hostID != instance.Nodes[0].ServerID {
		return errors.New("基础服务所在服务器已变更")
	}
	ctx, unlock, err := s.leaseSharedPublication(ctx, hostID, task.ID)
	if err != nil {
		return err
	}
	defer unlock()
	servers, err := s.serverStore()
	if err != nil {
		return err
	}
	host, err := servers.Get(ctx, hostID)
	if err != nil {
		return err
	}
	if err := store.Observe(ctx, instance.ID, "deploying", "正在执行服务任务"); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			status, detail := "failed", result.Error()
			if ctx.Err() != nil {
				status, detail = "unknown", "任务中断，请检测远端实例后重试"
			}
			finish, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_ = store.Observe(finish, instance.ID, status, detail)
		}
	}()
	remote := server.NewRemote()
	if instance.Kind == baseservice.ZooKeeper {
		reporter.Progress(75, "正在检测 ZooKeeper 客户端端口")
		if err := remote.ProbeBaseService(ctx, host, serviceProtocolInput(instance, protocol.Login{}), ""); err != nil {
			return err
		}
		return store.Observe(ctx, instance.ID, "ready", "ZooKeeper 客户端端口可连接")
	}
	reporter.Progress(15, "正在核对服务配置和账号")
	accounts, err := loadBaseServiceAccounts(ctx, store, instance.ID)
	if err != nil {
		return err
	}
	if instance.Management == baseservice.Registered {
		if len(accounts) == 0 {
			return errors.New("请先登记此实例的应用账号")
		}
		if err := checkBaseServiceAccounts(ctx, remote, host, instance, accounts); err != nil {
			return err
		}
		return store.Observe(ctx, instance.ID, "ready", "登记实例可连接，应用账号认证通过")
	}
	admin, err := loadBaseServiceAdmin(ctx, instance)
	if err != nil {
		return err
	}
	if input.Action == "deploy" {
		if err := s.deployBaseService(ctx, reporter, remote, host, instance, input.InstallDocker, admin, accounts); err != nil {
			return err
		}
	}
	if input.Action == "restart" {
		reporter.Progress(45, "正在重启本实例容器")
		if err := remote.RestartBaseService(ctx, host, instance.ID); err != nil {
			return err
		}
	}
	mode := "check"
	if input.Action == "deploy" {
		mode = "configure"
	}
	probe := serviceProtocolInput(instance, protocol.Login{Username: baseservice.AdminUsername, Password: admin.Password})
	if instance.Kind == baseservice.Nacos {
		probe.Login.Username = "nacos"
	}
	probe.Action, probe.Accounts = mode, accounts
	reporter.Progress(75, "正在验证服务协议与应用账号")
	if err := waitForService(ctx, remote, host, probe); err != nil {
		return err
	}
	if err := checkBaseServiceAccounts(ctx, remote, host, instance, accounts); err != nil {
		return err
	}
	return store.Observe(ctx, instance.ID, "ready", "服务与应用账号验证通过")
}

func (s *SystemService) deployBaseService(ctx context.Context, reporter job.Reporter, remote *server.Remote, host server.Connection,
	instance baseservice.Instance, install bool, admin baseservice.AdminCredentials, accounts []protocol.Login) error {
	environment, err := remote.InspectDockerEnvironment(ctx, host)
	if err != nil {
		return err
	}
	if !environment.Ready || !environment.Compose {
		if !install {
			return errors.New(environment.Detail + "，请先准备服务器 Docker 环境")
		}
		reporter.Progress(22, "正在安装所需 Docker 组件")
		if err := remote.InstallDockerEnvironment(ctx, host); err != nil {
			return err
		}
	}
	if err := remote.VerifyServicePort(ctx, host, instance); err != nil {
		return err
	}
	var database *baseservice.RuntimeDatabase
	if instance.Kind == baseservice.Nacos {
		database, err = s.baseServiceDatabaseConfig(ctx, instance.Config)
		if err != nil {
			return err
		}
		reporter.Progress(32, "正在验证并初始化 Nacos 专用数据库")
		input := protocol.Input{Action: "initialize-database", Kind: baseservice.Nacos, Database: &protocol.Database{
			Host: database.Host, Port: database.Port, Name: database.Name, Username: database.Username,
			Password: database.Password, SSLMode: database.SSLMode, InstanceID: instance.ID, AdminPassword: admin.Password,
		}}
		if err := remote.ProbeBaseService(ctx, host, input, ""); err != nil {
			return err
		}
	}
	redisAccounts := make(map[string]baseservice.Access)
	if instance.Kind == baseservice.Redis {
		for _, account := range accounts {
			redisAccounts[account.Username+":"+baseservice.RedisPasswordHash(account.Password)] = account.Access
		}
	}
	template, _ := baseservice.FindTemplate(instance.Kind)
	reporter.Progress(44, "正在准备模板固定镜像")
	image, err := s.prepareServiceRuntimeImage(ctx, remote, host, template.Image, reporter)
	if err != nil {
		return err
	}
	archive, err := baseservice.RenderArchive(instance, image, admin, redisAccounts, database)
	if err != nil {
		return err
	}
	reporter.Progress(52, "正在启动服务与持久卷")
	return remote.ApplyBaseService(ctx, host, instance, archive)
}

func (s *SystemService) baseServiceDatabaseConfig(ctx context.Context, config baseservice.Config) (*baseservice.RuntimeDatabase, error) {
	store, err := s.databaseStore()
	if err != nil {
		return nil, err
	}
	connection, err := store.Get(ctx, config.DatabaseID)
	if err != nil {
		return nil, err
	}
	if connection.Driver != databasebrowser.DriverPostgres || connection.Environment != config.Environment {
		return nil, errors.New("请选择同环境的 Nacos 专用 PostgreSQL 连接")
	}
	password, err := databasebrowser.LoadPassword(ctx, connection.CredentialRef)
	if err != nil {
		return nil, errors.New("Nacos 专用数据库的凭据不可用")
	}
	return &baseservice.RuntimeDatabase{Host: connection.Host, Port: connection.Port, Name: connection.DatabaseName,
		Username: connection.Username, Password: password, SSLMode: connection.SSLMode}, nil
}

func loadBaseServiceAdmin(ctx context.Context, value baseservice.Instance) (baseservice.AdminCredentials, error) {
	var admin baseservice.AdminCredentials
	body, err := deployment.LoadEnvironmentSecret(ctx, value.CredentialRef)
	if err != nil || json.Unmarshal([]byte(body), &admin) != nil || admin.Password == "" {
		return admin, errors.New("服务初始化凭据不可用，请解锁共享工作区或检查钥匙串")
	}
	return admin, nil
}

func loadBaseServiceAccounts(ctx context.Context, store *baseservice.Store, instanceID string) ([]protocol.Login, error) {
	accounts, err := store.Accounts(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	result := make([]protocol.Login, 0, len(accounts))
	for _, account := range accounts {
		password, err := baseServiceAccountPassword(ctx, account)
		if err != nil {
			return nil, errors.New("应用账号凭据不可用，请检查共享工作区或钥匙串")
		}
		result = append(result, protocol.Login{Username: account.Username, Password: password, Access: account.Access})
	}
	return result, nil
}

func baseServiceAccountPassword(ctx context.Context, account baseservice.Account) (string, error) {
	if account.Access.Anonymous {
		return "", nil
	}
	return deployment.LoadEnvironmentSecret(ctx, account.CredentialRef)
}

func serviceProtocolInput(instance baseservice.Instance, login protocol.Login) protocol.Input {
	return protocol.Input{Action: "check", Kind: instance.Kind, Nodes: instance.Nodes, CAPEM: instance.CAPEM, Login: login}
}

func checkBaseServiceAccounts(ctx context.Context, remote *server.Remote, host server.Connection, value baseservice.Instance, accounts []protocol.Login) error {
	for _, account := range accounts {
		if err := remote.ProbeBaseService(ctx, host, serviceProtocolInput(value, account), ""); err != nil {
			return err
		}
	}
	return nil
}

func waitForService(ctx context.Context, remote *server.Remote, host server.Connection, input protocol.Input) error {
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		err := remote.ProbeBaseService(waitCtx, host, input, "")
		if err == nil {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return err
		case <-time.After(3 * time.Second):
		}
	}
}

func (s *SystemService) InspectBaseServiceRuntime(id string) (server.ContainerRuntimeDetails, error) {
	ctx, cancel := s.credentialTimeout(20 * time.Second)
	defer cancel()
	value, err := s.GetBaseService(id)
	if err != nil {
		return server.ContainerRuntimeDetails{}, err
	}
	if value.Management != baseservice.Managed || len(value.Nodes) == 0 {
		return server.ContainerRuntimeDetails{}, errors.New("运行检查需要由 iDeploy 管理的节点")
	}
	servers, err := s.serverStore()
	if err != nil {
		return server.ContainerRuntimeDetails{}, err
	}
	host, err := servers.Get(ctx, value.Nodes[0].ServerID)
	if err != nil {
		return server.ContainerRuntimeDetails{}, err
	}
	remote := server.NewRemote()
	if value.Kind == "postgres" || value.Kind == "mysql" {
		return remote.InspectManagedDatabase(ctx, host, id)
	}
	return remote.InspectBaseService(ctx, host, id)
}

func (s *SystemService) ListBaseServiceJobs(id string) ([]JobView, error) {
	store, _, _, err := s.readyState()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	jobs, err := store.List(ctx, 250)
	if err != nil {
		return nil, err
	}
	result := []JobView{}
	for _, task := range jobs {
		if task.Type != "service.instance" && task.Type != "database.instance" {
			continue
		}
		var input BaseServiceOperationInput
		if json.Unmarshal([]byte(task.Payload), &input) == nil && input.InstanceID == id {
			result = append(result, toJobView(task))
		}
	}
	return result, nil
}
