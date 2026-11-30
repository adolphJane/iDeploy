package baseservice

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/pbkdf2"
)

type RuntimeDatabase struct {
	Host, Name, Username, Password, SSLMode string
	Port                                    int
}

func WorkloadName(id string) string { return "ideploy-service-" + id }

func RedisPasswordHash(password string) string {
	hash := sha256.Sum256([]byte(password))
	return hex.EncodeToString(hash[:])
}

func RenderArchive(instance Instance, image string, admin AdminCredentials, accounts map[string]Access, database *RuntimeDatabase) (string, error) {
	config, err := instance.Config.Validate()
	if err != nil || !ValidID(instance.ID) || config.Management != Managed || admin.Password == "" {
		return "", errors.New("基础服务部署配置无效")
	}
	template, _ := FindTemplate(config.Kind)
	_, expectedDigest, _ := strings.Cut(template.Image, "@")
	_, actualDigest, found := strings.Cut(image, "@")
	if !found || actualDigest != expectedDigest {
		return "", errors.New("部署镜像须使用服务模板锁定的 Digest")
	}
	node := config.Nodes[0]
	ports := []string{config.BindIP + ":" + strconv.Itoa(node.Port) + ":" + strconv.Itoa(template.Port)}
	container := map[string]any{
		"container_name": WorkloadName(instance.ID),
		"image":          image, "restart": "unless-stopped",
		"labels": map[string]string{"com.ideploy.service-instance": instance.ID},
	}
	volumes := map[string]any{
		"data": map[string]any{"name": WorkloadName(instance.ID) + "-data", "external": true},
	}
	source := "data"
	if config.DataDirectory != "" {
		source = strings.ReplaceAll(config.DataDirectory, "$", "$$")
		volumes = nil
	}
	files := map[string]string{}
	switch instance.Kind {
	case Redis:
		container["volumes"] = []string{source + ":/data", "./config:/run/ideploy:ro"}
		container["command"] = []string{"redis-server", "/run/ideploy/redis.conf"}
		files["config/redis.conf"] = "bind 0.0.0.0\nport 6379\nappendonly yes\ndir /data\naclfile /run/ideploy/users.acl\n"
		acl, err := redisACL(admin.Password, accounts)
		if err != nil {
			return "", err
		}
		files["config/users.acl"] = acl
	case Kafka:
		container["volumes"] = []string{source + ":/var/lib/kafka/data", "./config:/run/ideploy:ro"}
		container["entrypoint"] = []string{"/bin/sh", "/run/ideploy/start-kafka"}
		if err := renderKafka(files, instance, admin, node); err != nil {
			return "", err
		}
	case Nacos:
		if database == nil || admin.Token == "" || admin.Identity == "" {
			return "", errors.New("Nacos 缺少数据库或认证配置")
		}
		ports = append(ports, config.BindIP+":"+strconv.Itoa(node.Port+1000)+":9848")
		container["volumes"] = []string{source + ":/home/nacos/data"}
		container["environment"] = nacosEnvironment(*database, admin)
	}
	container["ports"] = ports
	document := map[string]any{"services": map[string]any{"service": container}}
	if volumes != nil {
		document["volumes"] = volumes
	}
	content, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	files["compose.json"] = string(content)
	return archiveFiles(files)
}

func redisACL(password string, accounts map[string]Access) (string, error) {
	var acl strings.Builder
	acl.WriteString("user default off\nuser " + AdminUsername + " on #" + RedisPasswordHash(password) + " ~* &* +@all\n")
	for _, identity := range slices.Sorted(maps.Keys(accounts)) {
		access := accounts[identity]
		user, hash, ok := strings.Cut(identity, ":")
		if !ok || len(hash) != 64 || ValidateAccount(Redis, Managed, user, access) != nil {
			return "", errors.New("Redis 账号配置无效")
		}
		permissions := "+ping +hello +client|setinfo +select"
		if access.Read {
			permissions += " +@read"
		}
		if access.Write {
			permissions += " +@write"
		}
		fmt.Fprintf(&acl, "user %s on #%s ~%s* %s\n", user, hash, access.KeyPrefix, permissions+" -@dangerous")
	}
	return acl.String(), nil
}

func renderKafka(files map[string]string, instance Instance, admin AdminCredentials, node Node) error {
	id, err := base64.RawURLEncoding.DecodeString(instance.ClusterID)
	if err != nil || len(id) != 16 || admin.Cert == "" || admin.Key == "" {
		return errors.New("Kafka 启动凭据不可用")
	}
	certValue := func(value string) string { return strings.ReplaceAll(strings.TrimSpace(value), "\n", "\\n") }
	files["config/kafka.properties"] = `process.roles=broker,controller
node.id=1
controller.quorum.voters=1@127.0.0.1:29093
controller.listener.names=CONTROLLER
inter.broker.listener.name=INTERNAL
listeners=CLIENT://:9093,INTERNAL://127.0.0.1:29092,CONTROLLER://127.0.0.1:29093
listener.security.protocol.map=CLIENT:SASL_SSL,INTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT
advertised.listeners=CLIENT://` + node.Address() + `,INTERNAL://127.0.0.1:29092
ssl.keystore.type=PEM
ssl.keystore.key=` + certValue(admin.Key) + `
ssl.keystore.certificate.chain=` + certValue(admin.Cert) + `
listener.name.client.scram-sha-512.sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required;
sasl.enabled.mechanisms=SCRAM-SHA-512
authorizer.class.name=org.apache.kafka.metadata.authorizer.StandardAuthorizer
super.users=User:ideploy_admin;User:ANONYMOUS
allow.everyone.if.no.acl.found=false
log.dirs=/var/lib/kafka/data
auto.create.topics.enable=false
offsets.topic.replication.factor=1
transaction.state.log.replication.factor=1
transaction.state.log.min.isr=1
group.initial.rebalance.delay.ms=0
`
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	salted := pbkdf2.Key([]byte(admin.Password), salt, 4096, 64, sha512.New)
	files["config/broker-scram"] = `SCRAM-SHA-512=[name=ideploy_admin,iterations=4096,salt="` + base64.StdEncoding.EncodeToString(salt) +
		`",saltedpassword="` + base64.StdEncoding.EncodeToString(salted) + `"]`
	files["config/start-kafka"] = `#!/bin/sh
set -eu
export KAFKA_OPTS="${KAFKA_OPTS:-} -XX:-UseBASE64Intrinsics"
if [ ! -f /var/lib/kafka/data/meta.properties ]; then
  /opt/kafka/bin/kafka-storage.sh format -t '` + instance.ClusterID + `' -c /run/ideploy/kafka.properties --add-scram "$(cat /run/ideploy/broker-scram)"
fi
grep -qx 'cluster.id=` + instance.ClusterID + `' /var/lib/kafka/data/meta.properties
exec /opt/kafka/bin/kafka-server-start.sh /run/ideploy/kafka.properties
`
	return nil
}

func nacosEnvironment(database RuntimeDatabase, admin AdminCredentials) map[string]string {
	dbParam := "tcpKeepAlive=true&reWriteBatchedInserts=true"
	if database.SSLMode == "require" {
		dbParam += "&sslmode=require"
	} else {
		dbParam += "&sslmode=disable"
	}
	environment := map[string]string{
		"MODE": "standalone", "SPRING_DATASOURCE_PLATFORM": "postgresql",
		"POSTGRESQL_SERVICE_HOST": database.Host, "POSTGRESQL_SERVICE_PORT": strconv.Itoa(database.Port),
		"POSTGRESQL_SERVICE_USER": database.Username, "POSTGRESQL_SERVICE_PASSWORD": database.Password,
		"POSTGRESQL_SERVICE_DB_NAME": database.Name, "POSTGRESQL_SERVICE_DB_PARAM": dbParam,
		"NACOS_AUTH_ENABLE": "true", "NACOS_AUTH_ADMIN_ENABLE": "true", "NACOS_AUTH_CONSOLE_ENABLE": "true",
		"NACOS_AUTH_TOKEN": admin.Token, "NACOS_AUTH_IDENTITY_KEY": "ideploy", "NACOS_AUTH_IDENTITY_VALUE": admin.Identity,
		"JVM_XMS": "512m", "JVM_XMX": "512m", "JVM_XMN": "256m",
	}
	for name, value := range environment {
		environment[name] = strings.ReplaceAll(value, "$", "$$")
	}
	return environment
}

func archiveFiles(files map[string]string) (string, error) {
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name]
		mode := int64(0444)
		if name == "compose.json" {
			mode = 0600
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(content))}); err != nil {
			return "", err
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			return "", err
		}
	}
	err := tw.Close()
	return archive.String(), err
}
