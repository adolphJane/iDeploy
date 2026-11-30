package protocol

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"ideploy/internal/baseservice"
)

func kafka(ctx context.Context, input Input) error {
	config, err := tlsConfig(input.CAPEM)
	if err != nil {
		return err
	}
	brokers := make([]string, 0, len(input.Nodes))
	for _, node := range input.Nodes {
		brokers = append(brokers, node.Address())
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.DialTLSConfig(config),
		kgo.SASL(scram.Auth{User: input.Login.Username, Pass: input.Login.Password}.AsSha512Mechanism()),
		kgo.DialTimeout(4*time.Second), kgo.RetryTimeout(8*time.Second))
	if err != nil {
		return errors.New("Kafka 客户端参数无效")
	}
	defer client.Close()
	admin := kadm.NewClient(client)
	if input.Action == "configure" {
		for _, account := range input.Accounts {
			if err := configureKafkaAccount(ctx, admin, account); err != nil {
				return err
			}
		}
		return client.Ping(ctx)
	}

	topics := input.Login.Access.Topics()
	metadata, err := admin.Metadata(kadm.WithAuthorizedOps(ctx), topics...)
	if err != nil {
		return errors.New("Kafka 认证或元数据查询失败")
	}
	if len(metadata.Brokers) == 0 {
		return errors.New("Kafka 未返回可用 Broker")
	}
	for _, name := range topics {
		topic, exists := metadata.Topics[name]
		if !exists || topic.Err != nil || len(topic.Partitions) == 0 {
			return errors.New("Kafka Topic 不存在或账号缺少访问权限")
		}
		access := input.Login.Access
		if access.Read && !slices.Contains(topic.AuthorizedOperations, kadm.OpRead) ||
			access.Write && !slices.Contains(topic.AuthorizedOperations, kadm.OpWrite) {
			return errors.New("Kafka 账号缺少所需的 Topic 读写权限")
		}
	}
	dialer := tls.Dialer{Config: config, NetDialer: &net.Dialer{Timeout: 4 * time.Second}}
	for _, broker := range metadata.Brokers {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(broker.Host, strconv.Itoa(int(broker.Port))))
		if err != nil {
			return errors.New("应用网络无法通过 TLS 访问 Kafka 公告的 Broker")
		}
		conn.Close()
	}
	return nil
}

func configureKafkaAccount(ctx context.Context, admin *kadm.Client, account Login) error {
	access := account.Access
	if err := baseservice.ValidateAccount(baseservice.Kafka, baseservice.Managed, account.Username, access); err != nil {
		return err
	}
	for _, topic := range access.Topics() {
		_, err := admin.CreateTopic(ctx, 1, 1, nil, topic)
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			return errors.New("无法为应用预建 Kafka Topic")
		}
	}
	result, err := admin.AlterUserSCRAMs(ctx, nil, []kadm.UpsertSCRAM{
		{User: account.Username, Mechanism: kadm.ScramSha512, Iterations: 4096, Password: account.Password},
	})
	if err != nil || result[account.Username].Err != nil {
		return errors.New("无法设置 Kafka 应用账号")
	}
	principal := "User:" + account.Username
	operations := []kadm.ACLOperation{kadm.OpDescribe}
	if access.Read {
		operations = append(operations, kadm.OpRead)
	}
	if access.Write {
		operations = append(operations, kadm.OpWrite)
	}
	if err := createACLs(ctx, admin, kadm.NewACLs().Topics(access.Topics()...).Allow(principal).Operations(operations...).ResourcePatternType(kadm.ACLPatternLiteral)); err != nil {
		return errors.New("无法配置 Kafka Topic 权限")
	}
	if access.Read {
		for _, group := range access.Groups() {
			name, prefix := strings.CutSuffix(group, "*")
			pattern := kadm.ACLPatternLiteral
			if prefix {
				pattern = kadm.ACLPatternPrefixed
			}
			if err := createACLs(ctx, admin, kadm.NewACLs().Groups(name).Allow(principal).Operations(kadm.OpRead).ResourcePatternType(pattern)); err != nil {
				return errors.New("无法配置 Kafka 消费组权限")
			}
		}
	}
	return nil
}

func createACLs(ctx context.Context, admin *kadm.Client, request *kadm.ACLBuilder) error {
	results, err := admin.CreateACLs(ctx, request)
	if err != nil {
		return err
	}
	for _, result := range results {
		if result.Err != nil {
			return result.Err
		}
	}
	return nil
}
