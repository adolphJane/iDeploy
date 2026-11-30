package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"ideploy/internal/baseservice"
	"ideploy/internal/baseservice/protocol"
	"ideploy/internal/deployment"
	"ideploy/internal/server"
)

type serviceBindingCheck struct {
	InstanceID string         `json:"instanceId"`
	AccountID  string         `json:"accountId"`
	Name       string         `json:"name"`
	Variables  []string       `json:"variables"`
	Input      protocol.Input `json:"input"`
}

type serviceReleaseConfiguration struct {
	Environment string                `json:"environment"`
	Variables   map[string]string     `json:"variables"`
	Checks      []serviceBindingCheck `json:"checks"`
}

func (s *SystemService) ListDeploymentServiceBindings(deploymentID string) ([]baseservice.Binding, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := s.baseServiceStore()
	if err != nil {
		return nil, err
	}
	return store.Bindings(ctx, deploymentID)
}

func (s *SystemService) SetDeploymentServiceBinding(deploymentID string, binding baseservice.Binding) ([]baseservice.Binding, error) {
	ctx, cancel := s.credentialTimeout(12 * time.Second)
	defer cancel()
	deployments, err := s.deploymentStore()
	if err != nil {
		return nil, err
	}
	target, err := deployments.Get(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	if target.WorkloadKind == "compose" && target.ComposeRuntimePath == "" {
		return nil, errors.New("请先为此环境填写 Compose 运行文件")
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return nil, err
	}
	instance, err := store.Get(ctx, binding.InstanceID)
	if err != nil {
		return nil, err
	}
	if err := s.requireSharedServiceCatalog(ctx, instance.Kind); err != nil {
		return nil, err
	}
	binding, err = binding.Validate(instance.Kind)
	if err != nil {
		return nil, err
	}
	if target.Environment != instance.Environment || !baseservice.NamedEnvironment(target.Environment) {
		return nil, errors.New("请选择与部署目标处于同一环境的基础服务")
	}
	if err := store.SetBinding(ctx, deploymentID, binding); err != nil {
		return nil, err
	}
	return store.Bindings(ctx, deploymentID)
}

func (s *SystemService) DeleteDeploymentServiceBinding(deploymentID, bindingID string) ([]baseservice.Binding, error) {
	ctx, cancel := s.credentialTimeout(12 * time.Second)
	defer cancel()
	if err := s.requireSharedServiceCatalog(ctx); err != nil {
		return nil, err
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return nil, err
	}
	if err := store.DeleteBinding(ctx, deploymentID, bindingID); err != nil {
		return nil, err
	}
	return store.Bindings(ctx, deploymentID)
}

func (s *SystemService) resolveServiceBindings(ctx context.Context, target deployment.Target) (serviceReleaseConfiguration, error) {
	configuration := serviceReleaseConfiguration{Environment: target.Environment, Variables: map[string]string{}}
	store, err := s.baseServiceStore()
	if err != nil {
		return configuration, err
	}
	bindings, err := store.Bindings(ctx, target.ID)
	if err != nil || len(bindings) == 0 {
		return configuration, err
	}
	if target.WorkloadKind == "compose" && target.ComposeRuntimePath == "" {
		return configuration, errors.New("已绑定基础服务的 Compose 部署需要环境运行文件")
	}
	for _, binding := range bindings {
		instance, err := store.Get(ctx, binding.InstanceID)
		if err != nil {
			return configuration, err
		}
		account, err := store.Account(ctx, binding.AccountID)
		if err != nil {
			return configuration, err
		}
		if instance.Environment != target.Environment || account.InstanceID != instance.ID || len(instance.Nodes) == 0 {
			return configuration, errors.New("服务实例、应用账号和部署目标的环境不匹配")
		}
		password, err := baseServiceAccountPassword(ctx, account)
		if err != nil {
			return configuration, fmt.Errorf("服务 %s 的应用凭据不可用", instance.Name)
		}
		values := serviceBindingValues(instance, account, password)
		check := serviceBindingCheck{
			InstanceID: instance.ID, AccountID: account.ID, Name: instance.Name,
			Input: serviceProtocolInput(instance, protocol.Login{Username: account.Username, Password: password, Access: account.Access}),
		}
		for _, field := range baseservice.VariableFields(instance.Kind) {
			name := binding.VariableName(field)
			if _, exists := configuration.Variables[name]; exists {
				return configuration, fmt.Errorf("运行变量 %s 被多个服务绑定使用", name)
			}
			configuration.Variables[name] = values[field]
			check.Variables = append(check.Variables, name)
		}
		configuration.Checks = append(configuration.Checks, check)
	}
	return configuration, nil
}

func serviceBindingValues(instance baseservice.Instance, account baseservice.Account, password string) map[string]string {
	node := instance.Nodes[0]
	values := map[string]string{"USERNAME": account.Username, "PASSWORD": password}
	switch instance.Kind {
	case baseservice.Redis:
		values["HOST"], values["PORT"] = node.Host, strconv.Itoa(node.Port)
	case baseservice.Kafka:
		addresses := make([]string, 0, len(instance.Nodes))
		for _, node := range instance.Nodes {
			addresses = append(addresses, node.Address())
		}
		values["BOOTSTRAP_SERVERS"] = strings.Join(addresses, ",")
		values["SECURITY_PROTOCOL"], values["SASL_MECHANISM"] = "SASL_SSL", "SCRAM-SHA-512"
		values["CA_PEM_BASE64"] = base64.StdEncoding.EncodeToString([]byte(instance.CAPEM))
		values["TOPIC"], values["GROUP_ID"] = account.Access.Topic, account.Access.Group
		quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
		values["SASL_JAAS_CONFIG"] = `org.apache.kafka.common.security.scram.ScramLoginModule required username="` +
			quoted.Replace(account.Username) + `" password="` + quoted.Replace(password) + `";`
	case baseservice.Nacos:
		values["SERVER_ADDR"], values["NAMESPACE"] = node.Address(), account.Access.Namespace
	case baseservice.ZooKeeper:
		values["CONNECT_STRING"] = node.Address()
		values["CA_PEM_BASE64"] = base64.StdEncoding.EncodeToString([]byte(instance.CAPEM))
		if account.Access.Anonymous {
			values["USERNAME"] = ""
		}
	}
	return values
}

func mergeServiceVariables(environment, variables map[string]string) error {
	for name, value := range variables {
		if _, exists := environment[name]; exists {
			return fmt.Errorf("运行变量 %s 已配置，请选择不同的服务前缀或删除重复变量", name)
		}
		environment[name] = value
	}
	return nil
}

func (s *SystemService) checkDeploymentServices(ctx context.Context, target deployment.Target, host server.Connection) error {
	configuration, err := s.resolveServiceBindings(ctx, target)
	if err != nil || len(configuration.Checks) == 0 {
		return err
	}
	kinds := make([]string, 0, len(configuration.Checks))
	for _, check := range configuration.Checks {
		kinds = append(kinds, check.Input.Kind)
	}
	if err := s.requireSharedServiceCatalog(ctx, kinds...); err != nil {
		return err
	}
	environment, err := s.resolveDeploymentEnvironment(ctx, target.ID)
	if err != nil {
		return err
	}
	if err := mergeServiceVariables(environment, configuration.Variables); err != nil {
		return err
	}
	return s.probeServiceConfiguration(ctx, target, host, configuration)
}

func (s *SystemService) probeServiceConfiguration(ctx context.Context, target deployment.Target, host server.Connection, configuration serviceReleaseConfiguration) error {
	if len(configuration.Checks) == 0 {
		return nil
	}
	if configuration.Environment != target.Environment {
		return errors.New("服务发布快照与目标环境不一致")
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return err
	}
	remote := server.NewRemote()
	for _, check := range configuration.Checks {
		instance, err := store.Get(ctx, check.InstanceID)
		if err != nil || instance.Environment != target.Environment {
			return fmt.Errorf("此发布引用的服务 %s 已不可用", check.Name)
		}
		account, err := store.Account(ctx, check.AccountID)
		if err != nil || account.InstanceID != instance.ID {
			return fmt.Errorf("此发布引用的服务 %s 的账号已不可用", check.Name)
		}
		if err := remote.ProbeBaseService(ctx, host, check.Input, ""); err != nil {
			return fmt.Errorf("服务 %s 预检失败: %w", check.Name, err)
		}
	}
	return nil
}

func (s *SystemService) prepareServiceRelease(ctx context.Context, target deployment.Target, host server.Connection, releaseID, sourceID string) error {
	store, err := s.baseServiceStore()
	if err != nil {
		return err
	}
	var configuration serviceReleaseConfiguration
	if sourceID != "" {
		configuration, err = s.serviceReleaseConfiguration(ctx, sourceID)
	} else {
		configuration, err = s.serviceReleaseConfiguration(ctx, releaseID)
		if err == nil && len(configuration.Checks) == 0 {
			configuration, err = s.resolveServiceBindings(ctx, target)
		}
	}
	if err != nil || len(configuration.Checks) == 0 {
		return err
	}
	environment, err := s.resolveDeploymentEnvironment(ctx, target.ID)
	if err != nil {
		return err
	}
	if err := mergeServiceVariables(environment, configuration.Variables); err != nil {
		return err
	}
	if err := s.probeServiceConfiguration(ctx, target, host, configuration); err != nil {
		return err
	}
	body, err := json.Marshal(configuration)
	if err != nil {
		return err
	}
	if len(body) > 140*1024 {
		return errors.New("本次发布的服务配置过大")
	}
	metadata := make([]map[string]string, 0, len(configuration.Checks))
	for _, check := range configuration.Checks {
		metadata = append(metadata, map[string]string{"instanceId": check.InstanceID, "accountId": check.AccountID, "name": check.Name})
	}
	references, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	envelope, err := deployment.SealManifestEnvelope(ctx, string(body))
	if err != nil {
		return err
	}
	return store.SaveReleaseConfiguration(ctx, releaseID, string(references), envelope)
}

func (s *SystemService) serviceReleaseConfiguration(ctx context.Context, releaseID string) (serviceReleaseConfiguration, error) {
	var configuration serviceReleaseConfiguration
	if releaseID == "" {
		return configuration, nil
	}
	store, err := s.baseServiceStore()
	if err != nil {
		return configuration, err
	}
	references, envelope, err := store.ReleaseConfiguration(ctx, releaseID)
	if err != nil || references == "" {
		return configuration, err
	}
	if envelope == "" {
		return configuration, errors.New("服务配置快照正在同步，请解锁共享工作区后重试")
	}
	body, err := deployment.OpenManifestEnvelope(ctx, envelope)
	if err != nil {
		return configuration, err
	}
	err = json.Unmarshal([]byte(body), &configuration)
	return configuration, err
}

func (s *SystemService) verifyReleaseServiceNetworks(ctx context.Context, releaseID string, target deployment.Target, host server.Connection, manifest string) error {
	configuration, err := s.serviceReleaseConfiguration(ctx, releaseID)
	if err != nil || len(configuration.Checks) == 0 {
		return err
	}
	return verifyServiceNetworks(ctx, configuration, target, host, manifest)
}

func verifyServiceNetworks(ctx context.Context, configuration serviceReleaseConfiguration, target deployment.Target, host server.Connection, manifest string) error {
	remote := server.NewRemote()
	containers, err := remote.ListContainers(ctx, host)
	if err != nil {
		return err
	}
	workloads := deployment.Match(target, containers)
	var config struct {
		Services map[string]struct {
			Environment map[string]any `yaml:"environment"`
		} `yaml:"services"`
	}
	if target.WorkloadKind == "compose" {
		if err := yaml.Unmarshal([]byte(manifest), &config); err != nil {
			return errors.New("无法读取 Compose 服务绑定的运行清单")
		}
	}
	ids := make([]string, 0, len(workloads))
	for _, workload := range workloads {
		ids = append(ids, workload.ID)
	}
	details, err := remote.InspectContainerRuntime(ctx, host, ids)
	if err != nil {
		return err
	}
	for _, check := range configuration.Checks {
		verified := false
		for _, workload := range details {
			if target.WorkloadKind == "compose" && !usesServiceVariables(config.Services[workload.Service].Environment, check.Variables, configuration.Variables) {
				continue
			}
			if err := remote.ProbeBaseService(ctx, host, check.Input, workload.ID); err != nil {
				return fmt.Errorf("应用容器无法使用服务 %s: %w", check.Name, err)
			}
			verified = true
		}
		if !verified {
			return fmt.Errorf("运行清单未向应用容器传递服务 %s 的变量", check.Name)
		}
	}
	return nil
}

func usesServiceVariables(environment map[string]any, names []string, values map[string]string) bool {
	for _, name := range names {
		value := values[name]
		if value == "" {
			continue
		}
		if actual, _ := environment[name].(string); actual == value {
			return true
		}
		// Compose may alias a generated variable to a name expected by the application.
		// Use a credential or full connection address as evidence, rather than
		// matching generic values such as a username, mechanism or port.
		if len(value) >= 12 {
			for _, actual := range environment {
				if text, ok := actual.(string); ok && text == value {
					return true
				}
			}
		}
	}
	return false
}
