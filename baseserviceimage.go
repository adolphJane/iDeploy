package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ideploy/internal/job"
	"ideploy/internal/registry"
	"ideploy/internal/server"
)

func mirroredServiceImage(image string, settings BuildProxySettingsInput) string {
	upstream, repository, ok := strings.Cut(image, "/")
	if !ok || settings.Mode == "disabled" {
		return ""
	}
	for _, rule := range settings.Rules {
		if rule.Upstream == upstream {
			return rule.Mirror + "/" + repository
		}
	}
	return ""
}

func (s *SystemService) prepareServiceRuntimeImage(ctx context.Context, remote *server.Remote, host server.Connection, image string, reporter job.Reporter) (string, error) {
	db, err := s.systemDatabase()
	if err != nil {
		return "", err
	}
	settings, err := loadBuildProxySettings(ctx, db)
	if err != nil {
		return "", err
	}
	mirror := mirroredServiceImage(image, settings)
	if mirror == "" {
		if settings.Mode == "required" {
			return "", errors.New("基础服务镜像的上游仓库尚未配置必需的代理规则")
		}
		return image, remote.PullBaseServiceImage(ctx, host, image)
	}
	if err := s.pullServiceMirror(ctx, remote, host, mirror); err != nil {
		if settings.Mode == "required" || ctx.Err() != nil {
			return "", fmt.Errorf("基础服务镜像代理拉取失败: %w", err)
		}
		reporter.Log("代理拉取未完成，按优先代理策略使用上游镜像")
		return image, remote.PullBaseServiceImage(ctx, host, image)
	}
	reporter.Log("已使用代理仓库 " + strings.SplitN(mirror, "/", 2)[0] + " 的固定镜像")
	return mirror, nil
}

func (s *SystemService) pullServiceMirror(ctx context.Context, remote *server.Remote, host server.Connection, image string) error {
	if _, err := remote.InspectLocalImageID(ctx, host, image); err == nil {
		return nil
	}
	endpoint := strings.SplitN(image, "/", 2)[0]
	store, err := s.registryStore()
	if err != nil {
		return err
	}
	connections, err := store.List(ctx)
	if err != nil {
		return err
	}
	for _, connection := range connections {
		if !strings.EqualFold(registry.DockerHost(connection.Endpoint), endpoint) || connection.Username == "" || connection.CredentialRef == "" {
			continue
		}
		password, err := registry.LoadPassword(ctx, connection.CredentialRef)
		if err != nil {
			return errors.New("已保存的代理仓库凭据不可用")
		}
		if err := remote.LoginRegistry(ctx, host, endpoint, connection.Username, password); err != nil {
			return errors.New("目标服务器无法登录代理仓库")
		}
		break
	}
	return remote.PullBaseServiceImage(ctx, host, image)
}
