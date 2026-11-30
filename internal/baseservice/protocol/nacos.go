package protocol

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
	"ideploy/internal/baseservice"
)

//go:embed nacos-postgresql-3.3.0.sql
var nacosSchema string

type Database struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Name          string `json:"name"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	SSLMode       string `json:"sslMode"`
	InstanceID    string `json:"instanceId"`
	AdminPassword string `json:"adminPassword"`
}

func initializeDatabase(ctx context.Context, db *Database) error {
	if db == nil || db.AdminPassword == "" || !baseservice.ValidID(db.InstanceID) || !baseservice.ValidHost(db.Host) || db.Port < 1 || db.Port > 65535 {
		return errors.New("Nacos 专用数据库配置无效")
	}
	dsn := &url.URL{Scheme: "postgres", Host: net.JoinHostPort(db.Host, strconv.Itoa(db.Port)), Path: "/" + db.Name,
		User: url.UserPassword(db.Username, db.Password), RawQuery: url.Values{"sslmode": {db.SSLMode}}.Encode()}
	conn, err := pgx.Connect(ctx, dsn.String())
	if err != nil {
		return errors.New("应用服务器无法通过指定账号访问 Nacos 专用数据库")
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		return errors.New("无法开启 Nacos 数据库初始化事务")
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('ideploy.nacos.schema'))"); err != nil {
		return errors.New("无法锁定 Nacos 初始化")
	}
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO public"); err != nil {
		return errors.New("无法选择 Nacos 数据库的 public schema")
	}
	var marker bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('public.ideploy_nacos_instance') IS NOT NULL").Scan(&marker); err != nil {
		return errors.New("无法读取 Nacos 数据库状态")
	}
	if marker {
		var id string
		if err := tx.QueryRow(ctx, "SELECT instance_id FROM ideploy_nacos_instance").Scan(&id); err != nil || id != db.InstanceID {
			return errors.New("该数据库已属于另一个 Nacos 实例")
		}
		return tx.Commit(ctx)
	}
	var occupied bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_tables WHERE schemaname='public')").Scan(&occupied); err != nil || occupied {
		return errors.New("首次部署 Nacos 需要专用的空 PostgreSQL 数据库")
	}
	if _, err := tx.Exec(ctx, nacosSchema, pgx.QueryExecModeSimpleProtocol); err != nil {
		return errors.New("Nacos PostgreSQL 3.3.0 数据结构初始化失败")
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(db.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		return errors.New("无法初始化 Nacos 管理员凭据")
	}
	if _, err := tx.Exec(ctx, "INSERT INTO users(username,password,enabled) VALUES('nacos',$1,true)", string(hashed)); err != nil {
		return errors.New("无法初始化 Nacos 管理员用户")
	}
	if _, err := tx.Exec(ctx, "INSERT INTO roles(username,role) VALUES('nacos','ROLE_ADMIN')"); err != nil {
		return errors.New("无法初始化 Nacos 管理员角色")
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE ideploy_nacos_instance(instance_id text PRIMARY KEY)"); err != nil {
		return errors.New("无法记录 Nacos 数据库归属")
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ideploy_nacos_instance VALUES ($1)", db.InstanceID); err != nil {
		return errors.New("无法记录 Nacos 数据库归属")
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("无法提交 Nacos 数据库初始化")
	}
	return nil
}

type nacosClient struct {
	address string
	token   string
	client  *http.Client
}

type nacosResponse struct {
	Code        *int            `json:"code"`
	Data        json.RawMessage `json:"data"`
	AccessToken string          `json:"accessToken"`
}

func (c *nacosClient) call(ctx context.Context, method, endpoint string, parameters url.Values) (nacosResponse, error) {
	var response nacosResponse
	var body io.Reader
	address := c.address + "/nacos/v3/" + endpoint
	if method == http.MethodGet {
		address += "?" + parameters.Encode()
	} else {
		body = strings.NewReader(parameters.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return response, errors.New("Nacos 请求参数无效")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.token != "" {
		req.Header.Set("accessToken", c.token)
	}
	result, err := c.client.Do(req)
	if err != nil {
		return response, errors.New("Nacos HTTP 请求失败")
	}
	defer result.Body.Close()
	if result.StatusCode < 200 || result.StatusCode > 299 {
		return response, errors.New("Nacos 拒绝了请求")
	}
	if err := json.NewDecoder(io.LimitReader(result.Body, 1<<20)).Decode(&response); err != nil {
		return response, errors.New("Nacos 返回格式无效")
	}
	if response.Code != nil && *response.Code != 0 {
		return response, errors.New("Nacos 拒绝了请求")
	}
	return response, nil
}

func (c *nacosClient) login(ctx context.Context, login Login) (string, error) {
	result, err := c.call(ctx, http.MethodPost, "auth/user/login", url.Values{"username": {login.Username}, "password": {login.Password}})
	if err != nil {
		return "", errors.New("Nacos 账号认证失败")
	}
	if result.AccessToken != "" {
		return result.AccessToken, nil
	}
	var data struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(result.Data, &data); err != nil || data.AccessToken == "" {
		return "", errors.New("Nacos 未返回身份令牌")
	}
	return data.AccessToken, nil
}

func nacos(ctx context.Context, input Input) error {
	node := input.Nodes[0]
	if node.Port > 64535 {
		return errors.New("Nacos gRPC 端口超出范围")
	}
	client := nacosClient{address: "http://" + node.Address(), client: &http.Client{
		Timeout: 6 * time.Second, Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	defer client.client.CloseIdleConnections()
	token, err := client.login(ctx, input.Login)
	if err != nil {
		return err
	}
	client.token = token
	if input.Action == "configure" {
		for _, account := range input.Accounts {
			if err := client.configureAccount(ctx, account); err != nil {
				return err
			}
		}
	}
	conn, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(node.Host, strconv.Itoa(node.Port+1000)))
	if err != nil {
		return errors.New("应用网络无法访问 Nacos gRPC 端口")
	}
	return conn.Close()
}

func (c *nacosClient) configureAccount(ctx context.Context, account Login) error {
	if err := baseservice.ValidateAccount(baseservice.Nacos, baseservice.Managed, account.Username, account.Access); err != nil {
		return err
	}
	namespace := account.Access.Namespace
	result, err := c.call(ctx, http.MethodGet, "admin/core/namespace/check", url.Values{"namespaceId": {namespace}})
	if err != nil {
		return errors.New("无法检查 Nacos Namespace")
	}
	if string(result.Data) == "false" {
		if _, err := c.call(ctx, http.MethodPost, "admin/core/namespace", url.Values{"namespaceId": {namespace}, "namespaceName": {namespace}}); err != nil {
			return errors.New("无法创建 Nacos Namespace")
		}
	}
	if _, err := c.login(ctx, account); err != nil {
		if _, err := c.call(ctx, http.MethodPost, "auth/user", url.Values{"username": {account.Username}, "password": {account.Password}}); err != nil {
			return errors.New("无法创建 Nacos 应用账号，或同名账号已存在")
		}
	}
	role := "ideploy_" + account.Username
	params := url.Values{"role": {role}, "username": {account.Username}}
	// A retry can follow a completed role or permission write.
	_, _ = c.call(ctx, http.MethodPost, "auth/role", params)
	resource := namespace + ":*:*"
	permission := url.Values{"role": {role}, "resource": {resource}, "action": {"rw"}}
	if _, err := c.call(ctx, http.MethodPost, "auth/permission", permission); err != nil {
		if check, checkErr := c.call(ctx, http.MethodGet, "auth/permission", permission); checkErr != nil || string(check.Data) == "false" {
			return errors.New("无法授予 Nacos 命名空间权限")
		}
	}
	return nil
}
