// Package baseservice describes infrastructure services shared by application deployments.
package baseservice

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	Redis     = "redis"
	Kafka     = "kafka"
	Nacos     = "nacos"
	Postgres  = "postgres"
	ZooKeeper = "zookeeper"

	Managed             = "managed"
	Registered          = "registered"
	AnonymousAccount    = "anonymous"
	ZooKeeperClientPort = 2181
)

type Template struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Port    int    `json:"port"`
	Image   string `json:"image,omitempty"`
}

func Templates() []Template {
	return []Template{
		{Kind: Postgres, Name: "PostgreSQL", Version: "17", Port: 5432},
		{Kind: "mysql", Name: "MySQL", Version: "8.4", Port: 3306},
		{Kind: Redis, Name: "Redis", Version: "8.2", Port: 6379, Image: "docker.io/library/redis:8.2@sha256:bb302517211721bf85ae3152b663c848a7cb36e79b02d69239ce20b5ddce95be"},
		{Kind: Kafka, Name: "Kafka", Version: "4.4.0", Port: 9093, Image: "docker.io/apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f"},
		{Kind: Nacos, Name: "Nacos", Version: "3.3.0", Port: 8848, Image: "quay.io/herodotus-cloud/nacos-server:v3.3.0@sha256:bf18e41d09efd4e72edc46b010d42dca49f776421413cb2637be1fff0d6ef90f"},
	}
}

func RegistrationOnly(kind string) bool {
	return kind == Postgres || kind == ZooKeeper
}

func SupportsManagement(kind, management string) bool {
	if RegistrationOnly(kind) {
		return management == Registered
	}
	template, known := FindTemplate(kind)
	return known && template.Image != "" && (management == Managed || management == Registered)
}

func FindTemplate(kind string) (Template, bool) {
	for _, template := range Templates() {
		if template.Kind == kind {
			return template, true
		}
	}
	return Template{}, false
}

type Node struct {
	ID       string `json:"id,omitempty"`
	ServerID string `json:"serverId,omitempty"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
}

func (n Node) Address() string { return net.JoinHostPort(n.Host, strconv.Itoa(n.Port)) }

type Config struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Environment   string `json:"environment"`
	Management    string `json:"management"`
	Version       string `json:"version"`
	Nodes         []Node `json:"nodes"`
	BindIP        string `json:"bindIp,omitempty"`
	DataDirectory string `json:"dataDirectory,omitempty"`
	DatabaseID    string `json:"databaseId,omitempty"`
	CAPEM         string `json:"caPem,omitempty"`
}

type Instance struct {
	Config
	ID            string `json:"id"`
	ClusterID     string `json:"-"`
	CredentialRef string `json:"-"`
	CreatedAt     string `json:"createdAt"`
	Status        string `json:"status"`
	Detail        string `json:"detail,omitempty"`
	CheckedAt     string `json:"checkedAt,omitempty"`
	AccountCount  int    `json:"accountCount"`
}

type Access struct {
	Anonymous bool   `json:"anonymous,omitempty"`
	Topic     string `json:"topic,omitempty"`
	Group     string `json:"group,omitempty"`
	Read      bool   `json:"read,omitempty"`
	Write     bool   `json:"write,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	KeyPrefix string `json:"keyPrefix,omitempty"`
}

type Account struct {
	ID            string `json:"id"`
	InstanceID    string `json:"instanceId"`
	Username      string `json:"username"`
	Access        Access `json:"access"`
	CredentialRef string `json:"-"`
}

type Binding struct {
	ID           string            `json:"id,omitempty"`
	DeploymentID string            `json:"deploymentId,omitempty"`
	InstanceID   string            `json:"instanceId"`
	AccountID    string            `json:"accountId"`
	Prefix       string            `json:"prefix"`
	Mapping      map[string]string `json:"mapping,omitempty"`
}

type Reference struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
}

var (
	idPattern       = regexp.MustCompile(`^[a-f0-9]{32}$`)
	dnsPattern      = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	resourcePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	prefixPattern   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
	envPattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

func ValidID(value string) bool          { return idPattern.MatchString(value) }
func NamedEnvironment(value string) bool { return value == "test" || value == "production" }

func NewID() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

func ValidHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && !ip.IsUnspecified() && !ip.IsMulticast()
	}
	if len(host) > 253 || !dnsPattern.MatchString(host) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

func (c Config) Validate() (Config, error) {
	c.Name = strings.TrimSpace(c.Name)
	c.Version = strings.TrimSpace(c.Version)
	if c.Name == "" || len([]rune(c.Name)) > 80 || strings.ContainsAny(c.Name, "\r\n\x00") || !NamedEnvironment(c.Environment) {
		return c, errors.New("请填写实例名称并选择开发或正式环境")
	}
	if !SupportsManagement(c.Kind, c.Management) {
		return c, errors.New("服务类型或管理方式无效")
	}
	template, _ := FindTemplate(c.Kind)
	defaultPort := template.Port
	if c.Kind == ZooKeeper {
		defaultPort = ZooKeeperClientPort
	}
	if c.Version == "" && c.Management == Managed {
		c.Version = template.Version
	}
	if (c.Version != "" && !resourcePattern.MatchString(c.Version)) || (c.Management == Managed && c.Version != template.Version) {
		return c, errors.New("服务版本无效")
	}
	if len(c.Nodes) == 0 || len(c.Nodes) > 32 || (len(c.Nodes) != 1 && (c.Kind != Kafka || c.Management != Registered)) {
		return c, errors.New("请为服务填写有效的节点地址")
	}
	c.Nodes = append([]Node(nil), c.Nodes...)
	seen := make(map[string]bool)
	for index := range c.Nodes {
		node := &c.Nodes[index]
		node.Host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(node.Host), "."))
		node.ServerID = strings.TrimSpace(node.ServerID)
		if node.Port == 0 {
			node.Port = defaultPort
		}
		if !ValidHost(node.Host) || node.Port < 1 || node.Port > 65535 || seen[node.Address()] {
			return c, errors.New("节点地址或端口无效，且每个节点必须唯一")
		}
		if c.Kind == Nacos && node.Port > 64535 {
			return c, errors.New("Nacos 端口必须为 gRPC 监听预留 1000 的偏移量")
		}
		seen[node.Address()] = true
	}
	if len(c.CAPEM) > 96*1024 || !validCAPEM(c.CAPEM) {
		return c, errors.New("请上传公开的 CA 证书")
	}
	if c.Management == Registered {
		if c.BindIP != "" || c.DatabaseID != "" || c.DataDirectory != "" {
			return c, errors.New("登记服务只需要远程连接参数")
		}
		return c, nil
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(c.BindIP))
	if err != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback()) || c.Nodes[0].ServerID == "" {
		return c, errors.New("请选择服务器并填写该主机的私网 IPv4 监听地址")
	}
	c.BindIP = ip.String()
	if c.Kind == Nacos && c.DatabaseID == "" {
		return c, errors.New("请选择同环境的 Nacos 专用 PostgreSQL 连接")
	}
	if c.Kind != Nacos && c.DatabaseID != "" {
		return c, errors.New("此服务模板不使用数据库")
	}
	if c.DataDirectory != "" && (!path.IsAbs(c.DataDirectory) || c.DataDirectory == "/" || path.Clean(c.DataDirectory) != c.DataDirectory || strings.ContainsAny(c.DataDirectory, ":\r\n\x00")) {
		return c, errors.New("数据目录必须是目标服务器上的非根绝对路径")
	}
	return c, nil
}

func validCAPEM(value string) bool {
	data := []byte(strings.TrimSpace(value))
	for len(data) > 0 {
		if !strings.HasPrefix(string(data), "-----BEGIN CERTIFICATE-----") {
			return false
		}
		cert, remaining := pem.Decode(data)
		if cert == nil || cert.Type != "CERTIFICATE" {
			return false
		}
		if _, err := x509.ParseCertificate(cert.Bytes); err != nil {
			return false
		}
		data = []byte(strings.TrimSpace(string(remaining)))
	}
	return true
}

func (a Access) Topics() []string {
	if a.Topic == "" {
		return nil
	}
	return strings.Split(a.Topic, ",")
}

func (a Access) Groups() []string {
	if a.Group == "" {
		return nil
	}
	return strings.Split(a.Group, ",")
}

func ValidateAccount(kind, management, username string, access Access) error {
	if kind == Postgres {
		return errors.New("请在数据库连接中配置 PostgreSQL 账号")
	}
	if access.Anonymous {
		if kind != ZooKeeper || management != Registered || username != AnonymousAccount {
			return errors.New("所选服务不支持无认证连接")
		}
		return nil
	}
	if !resourcePattern.MatchString(username) || (management == Managed && (username == "ideploy_admin" || username == "default" || username == "nacos")) {
		return errors.New("账号名称无效或已保留")
	}
	for _, name := range []string{access.Namespace, access.KeyPrefix} {
		if name != "" && !resourcePattern.MatchString(name) {
			return errors.New("Topic、消费组、命名空间或键前缀无效")
		}
	}
	if kind == Kafka && (access.Topic == "" || (!access.Read && !access.Write) || (access.Read && access.Group == "")) {
		return errors.New("Kafka 应用账号需要 Topic 和读写权限，消费者还需要消费组")
	}
	if kind == Kafka {
		if len(access.Topics()) > 24 || len(access.Groups()) > 24 {
			return errors.New("每个账号最多配置 24 个 Topic 或消费组")
		}
		for _, topic := range access.Topics() {
			if !resourcePattern.MatchString(topic) || strings.HasPrefix(topic, "__") {
				return errors.New("请填写逗号分隔的有效 Kafka Topic")
			}
		}
		for _, group := range access.Groups() {
			if !resourcePattern.MatchString(strings.TrimSuffix(group, "*")) {
				return errors.New("请填写有效的消费组，前缀匹配可在组名后加 *")
			}
		}
	}
	if kind == Redis && management == Managed && (access.KeyPrefix == "" || (!access.Read && !access.Write)) {
		return errors.New("Redis 应用账号需要键前缀和读写权限")
	}
	if kind == Nacos && (access.Namespace == "" || len(username) > 40) {
		return errors.New("请输入 Nacos 命名空间 ID")
	}
	return nil
}

func VariableFields(kind string) []string {
	switch kind {
	case Redis:
		return []string{"HOST", "PORT", "USERNAME", "PASSWORD"}
	case Kafka:
		return []string{"BOOTSTRAP_SERVERS", "SECURITY_PROTOCOL", "SASL_MECHANISM", "USERNAME", "PASSWORD", "CA_PEM_BASE64", "SASL_JAAS_CONFIG", "TOPIC", "GROUP_ID"}
	case Nacos:
		return []string{"SERVER_ADDR", "NAMESPACE", "USERNAME", "PASSWORD"}
	case ZooKeeper:
		return []string{"CONNECT_STRING", "USERNAME", "PASSWORD", "CA_PEM_BASE64"}
	default:
		return nil
	}
}

func (b Binding) Validate(kind string) (Binding, error) {
	fields := VariableFields(kind)
	if len(fields) == 0 {
		return b, errors.New("请通过部署配置中的数据库关联此实例")
	}
	b.Prefix = strings.ToUpper(strings.TrimSpace(b.Prefix))
	if b.Prefix == "" {
		b.Prefix = strings.ToUpper(kind)
	}
	if !prefixPattern.MatchString(b.Prefix) {
		return b, errors.New("变量前缀须以字母开头，最多 32 位字母、数字或下划线")
	}
	valid := make(map[string]bool)
	for _, field := range fields {
		valid[field] = true
	}
	seen := make(map[string]bool)
	for field, name := range b.Mapping {
		if !valid[field] || !envPattern.MatchString(name) || name == "IDEPLOY_BASE_PATH" || name == "IMAGE_TAG" ||
			name == "HOME" || name == "PATH" || strings.HasPrefix(name, "IDEPLOY_DATABASE_") || strings.HasPrefix(name, "DOCKER_") || strings.HasPrefix(name, "COMPOSE_") {
			return b, fmt.Errorf("服务变量映射 %s 无效", field)
		}
	}
	for _, field := range fields {
		name := b.VariableName(field)
		if seen[name] {
			return b, fmt.Errorf("服务变量 %s 重复", name)
		}
		seen[name] = true
	}
	return b, nil
}

func (b Binding) VariableName(field string) string {
	if name := b.Mapping[field]; name != "" {
		return name
	}
	return b.Prefix + "_" + field
}
