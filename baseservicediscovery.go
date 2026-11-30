package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"

	"ideploy/internal/baseservice"
	"ideploy/internal/server"
)

type DockerBaseServiceCandidate struct {
	ID        string             `json:"id"`
	ServiceID string             `json:"serviceId"`
	Name      string             `json:"name"`
	Kind      string             `json:"kind"`
	Image     string             `json:"image"`
	Version   string             `json:"version"`
	Endpoints []baseservice.Node `json:"endpoints"`
}

func dockerBaseServiceCandidate(host server.Connection, container server.Container) (DockerBaseServiceCandidate, bool) {
	if container.State != "running" || container.OneOff || container.ID == "" || container.Name == "" {
		return DockerBaseServiceCandidate{}, false
	}
	image, _, _ := strings.Cut(container.Image, "@")
	name, version, _ := strings.Cut(path.Base(image), ":")
	kind, clientPorts := dockerBaseServiceKind(name)
	if kind == "" {
		return DockerBaseServiceCandidate{}, false
	}
	if version == "latest" || len(version) > 100 {
		version = ""
	}
	// Preserve the registration when Docker replaces the container with
	// another instance of the same name and service type.
	identity := strings.Join([]string{"ideploy:docker-base-service", host.ID, container.Name, kind}, "\x00")
	sum := sha256.Sum256([]byte(identity))
	return DockerBaseServiceCandidate{
		ID: container.ID, ServiceID: hex.EncodeToString(sum[:16]),
		Name: container.Name, Kind: kind, Image: container.Image, Version: version,
		Endpoints: dockerBaseServiceEndpoints(host, container.Ports, clientPorts),
	}, true
}

func dockerBaseServiceKind(imageName string) (string, []int) {
	switch imageName {
	case "redis", "redis-stack", "redis-stack-server":
		return baseservice.Redis, []int{6379}
	case "kafka", "kafka-native", "cp-kafka", "cp-server":
		return baseservice.Kafka, []int{9092, 9093, 19092, 29092}
	case "nacos", "nacos-server":
		return baseservice.Nacos, []int{8848}
	case "postgres", "postgresql":
		return baseservice.Postgres, []int{5432}
	case "zookeeper", "zookeeper-server", "cp-zookeeper":
		return baseservice.ZooKeeper, []int{baseservice.ZooKeeperClientPort}
	default:
		return "", nil
	}
}

func dockerBaseServiceEndpoints(host server.Connection, ports string, clientPorts []int) []baseservice.Node {
	endpoints := []baseservice.Node{}
	seen := map[string]bool{}
	for _, item := range strings.Split(ports, ",") {
		published, internal, mapped := strings.Cut(strings.TrimSpace(item), "->")
		internal, tcp := strings.CutSuffix(internal, "/tcp")
		if !mapped || !tcp {
			continue
		}
		bind, hostPorts := "", published
		if colon := strings.LastIndexByte(published, ':'); colon >= 0 {
			bind, hostPorts = strings.Trim(published[:colon], "[]"), published[colon+1:]
		}
		address := dockerBaseServiceAddress(bind, host.Host)
		firstHost, lastHost := dockerPortRange(hostPorts)
		firstInternal, lastInternal := dockerPortRange(internal)
		if address == "" || firstHost == 0 || firstInternal == 0 || lastHost-firstHost != lastInternal-firstInternal {
			continue
		}
		for _, port := range clientPorts {
			if port < firstInternal || port > lastInternal {
				continue
			}
			node := baseservice.Node{ServerID: host.ID, Host: address, Port: firstHost + port - firstInternal}
			if !seen[node.Address()] {
				endpoints = append(endpoints, node)
				seen[node.Address()] = true
			}
		}
	}
	return endpoints
}

// An exposed port alone or a loopback-only binding is not an address an
// application can generally use. Leave those endpoints for review.
func dockerBaseServiceAddress(bind, serverHost string) string {
	if ip, err := netip.ParseAddr(bind); bind == "" || (err == nil && ip.IsUnspecified()) {
		bind = serverHost
	}
	bind = normalizeDockerServiceHost(bind)
	if ip, err := netip.ParseAddr(bind); err == nil && (ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		return ""
	}
	if bind == "localhost" || !baseservice.ValidHost(bind) {
		return ""
	}
	return bind
}

func normalizeDockerServiceHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}

func dockerPortRange(ports string) (int, int) {
	firstText, lastText, hasRange := strings.Cut(ports, "-")
	if !hasRange {
		lastText = firstText
	}
	first, firstErr := strconv.Atoi(firstText)
	last, lastErr := strconv.Atoi(lastText)
	if firstErr != nil || lastErr != nil || first < 1 || last < first || last > 65535 {
		return 0, 0
	}
	return first, last
}

func catalogDockerBaseService(serverID string, candidate DockerBaseServiceCandidate, instances []baseservice.Instance) (baseservice.Instance, bool) {
	for _, instance := range instances {
		if instance.ID == candidate.ServiceID {
			return instance, true
		}
		if instance.Kind != candidate.Kind {
			continue
		}
		for _, node := range instance.Nodes {
			if node.ServerID != "" && node.ServerID != serverID {
				continue
			}
			containerName := baseservice.WorkloadName(instance.ID)
			if instance.Kind == baseservice.Postgres {
				containerName = server.ManagedDatabaseContainerName(instance.ID)
			}
			managedContainer := instance.Management == baseservice.Managed && containerName == candidate.Name
			if node.ServerID == serverID && managedContainer {
				return instance, true
			}
			for _, endpoint := range candidate.Endpoints {
				if node.Port == endpoint.Port && normalizeDockerServiceHost(node.Host) == endpoint.Host {
					return instance, true
				}
			}
		}
	}
	return baseservice.Instance{}, false
}

func (s *SystemService) dockerBaseServiceCandidates(ctx context.Context, host server.Connection, containers []server.Container) ([]DockerBaseServiceCandidate, error) {
	candidates := make([]DockerBaseServiceCandidate, 0)
	for _, container := range containers {
		if candidate, ok := dockerBaseServiceCandidate(host, container); ok {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return candidates, nil
	}
	instances, err := s.listBaseServices(ctx)
	if err != nil {
		return nil, err
	}
	available := candidates[:0]
	for _, candidate := range candidates {
		if _, exists := catalogDockerBaseService(host.ID, candidate, instances); !exists {
			available = append(available, candidate)
		}
	}
	return available, nil
}

type DockerBaseServiceRegistration struct {
	baseservice.Instance
	SharedSyncPending bool `json:"sharedSyncPending,omitempty"`
}

func (s *SystemService) RegisterDockerBaseService(serverID, containerID string, input baseservice.Config) (DockerBaseServiceRegistration, error) {
	// Keep the catalog write consistent with shared snapshots. The normal
	// workspace reconciliation uploads the local record separately.
	s.sharedWriteMu.Lock()
	defer s.sharedWriteMu.Unlock()

	ctx, cancel := s.credentialTimeout(18 * time.Second)
	defer cancel()
	db, err := s.systemDatabase()
	if err != nil {
		return DockerBaseServiceRegistration{}, err
	}
	var mode string
	if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT mode FROM shared_sync_state WHERE id=1),'local')`).Scan(&mode); err != nil {
		return DockerBaseServiceRegistration{}, err
	}
	if mode != "local" && mode != "shared" {
		return DockerBaseServiceRegistration{}, errors.New("共享工作区迁移尚未完成，暂时无法登记")
	}
	servers, err := s.serverStore()
	if err != nil {
		return DockerBaseServiceRegistration{}, err
	}
	host, err := servers.Get(ctx, serverID)
	if err != nil {
		return DockerBaseServiceRegistration{}, err
	}
	deployments, err := s.deploymentStore()
	if err != nil {
		return DockerBaseServiceRegistration{}, err
	}
	containers, _, err := deployments.Snapshot(ctx, serverID)
	if err != nil {
		return DockerBaseServiceRegistration{}, errors.New("请刷新此服务器的容器清单后重新选择")
	}
	for _, container := range containers {
		if container.ID == containerID {
			if candidate, ok := dockerBaseServiceCandidate(host, container); ok {
				instance, err := s.registerDockerBaseService(ctx, host.ID, candidate, input)
				return DockerBaseServiceRegistration{Instance: instance, SharedSyncPending: mode == "shared" && err == nil}, err
			}
			break
		}
	}
	return DockerBaseServiceRegistration{}, errors.New("所选容器已变更，请刷新容器清单")
}

func (s *SystemService) registerDockerBaseService(ctx context.Context, serverID string, candidate DockerBaseServiceCandidate, input baseservice.Config) (baseservice.Instance, error) {
	store, err := s.baseServiceStore()
	if err != nil {
		return baseservice.Instance{}, err
	}
	instances, err := s.listBaseServices(ctx)
	if err != nil {
		return baseservice.Instance{}, err
	}
	if existing, found := catalogDockerBaseService(serverID, candidate, instances); found {
		return existing, nil
	}
	if input.Kind != candidate.Kind || len(input.Nodes) == 0 || input.Nodes[0].ServerID != serverID || input.Nodes[0].Port == 0 {
		return baseservice.Instance{}, errors.New("请确认服务类型、应用访问地址和端口")
	}
	input.Management = baseservice.Registered
	input, err = input.Validate()
	if err != nil {
		return baseservice.Instance{}, err
	}
	instance := baseservice.Instance{ID: candidate.ServiceID, Config: input}
	if err := store.Create(ctx, instance); err != nil {
		if existing, getErr := store.Get(ctx, instance.ID); getErr == nil {
			return existing, nil
		}
		return baseservice.Instance{}, err
	}
	return store.Get(ctx, instance.ID)
}
