// Package protocol checks services from the network of the deployment host.
package protocol

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"ideploy/internal/baseservice"
)

type Login struct {
	Username string             `json:"username"`
	Password string             `json:"password"`
	Access   baseservice.Access `json:"access,omitempty"`
}

type Input struct {
	Action   string             `json:"action"`
	Kind     string             `json:"kind"`
	Nodes    []baseservice.Node `json:"nodes"`
	CAPEM    string             `json:"caPem,omitempty"`
	Login    Login              `json:"login"`
	Accounts []Login            `json:"accounts,omitempty"`
	Database *Database          `json:"database,omitempty"`
}

func Run(ctx context.Context, input Input) error {
	if input.Action == "initialize-database" {
		return initializeDatabase(ctx, input.Database)
	}
	if (input.Action != "check" && input.Action != "configure") || len(input.Nodes) == 0 || len(input.Nodes) > 32 {
		return errors.New("服务检测参数无效")
	}
	for _, node := range input.Nodes {
		if !baseservice.ValidHost(node.Host) || node.Port < 1 || node.Port > 65535 {
			return errors.New("服务地址无效")
		}
	}
	switch input.Kind {
	case baseservice.Redis:
		if input.Action == "configure" {
			return redisCommand(ctx, input, "ACL", "LOAD")
		}
		return redisCommand(ctx, input, "PING")
	case baseservice.Kafka:
		return kafka(ctx, input)
	case baseservice.Nacos:
		return nacos(ctx, input)
	case baseservice.ZooKeeper:
		if input.Action == "check" {
			return zooKeeperEndpoint(ctx, input)
		}
		return errors.New("ZooKeeper 仅支持客户端端口检测")
	default:
		return errors.New("不支持此服务协议")
	}
}

func zooKeeperEndpoint(ctx context.Context, input Input) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	address := input.Nodes[0].Address()
	if input.CAPEM != "" {
		config, err := tlsConfig(input.CAPEM)
		if err != nil {
			return err
		}
		conn, err := (&tls.Dialer{NetDialer: dialer, Config: config}).DialContext(ctx, "tcp", address)
		if err != nil {
			return errors.New("ZooKeeper TLS 连接失败")
		}
		return conn.Close()
	}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return errors.New("ZooKeeper TCP 连接失败")
	}
	return conn.Close()
}

func tlsConfig(ca string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("CA 证书无法解析")
		}
		config.RootCAs = pool
	}
	return config, nil
}

func redisCommand(ctx context.Context, input Input, args ...string) error {
	var conn net.Conn
	var err error
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if input.CAPEM != "" {
		config, err := tlsConfig(input.CAPEM)
		if err != nil {
			return err
		}
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: config}).DialContext(ctx, "tcp", input.Nodes[0].Address())
		if err != nil {
			return errors.New("Redis TLS 连接失败")
		}
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", input.Nodes[0].Address())
		if err != nil {
			return errors.New("Redis TCP 连接失败")
		}
	}
	defer conn.Close()
	deadline, ok := ctx.Deadline()
	if ok {
		_ = conn.SetDeadline(deadline)
	}
	reader := bufio.NewReader(conn)
	issue := func(arguments ...string) error {
		var command strings.Builder
		command.WriteString("*" + strconv.Itoa(len(arguments)) + "\r\n")
		for _, arg := range arguments {
			fmt.Fprintf(&command, "$%d\r\n%s\r\n", len(arg), arg)
		}
		if _, err := io.WriteString(conn, command.String()); err != nil {
			return err
		}
		reply, err := reader.ReadSlice('\n')
		if err != nil || len(reply) == 0 || reply[0] != '+' {
			return errors.New("Redis 命令失败")
		}
		return nil
	}
	if err := issue("AUTH", input.Login.Username, input.Login.Password); err != nil {
		return errors.New("Redis 账号认证失败")
	}
	if err := issue(args...); err != nil {
		return errors.New("Redis 指令权限检查失败")
	}
	return nil
}
