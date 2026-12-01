package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"ideploy/internal/credentialstore"
	"ideploy/internal/server"
	"ideploy/internal/sharedworkspace"
)

const sharedPairingPrefix = "ideploy-pair-v1."
const maxSharedPairingLength = 32768

type SharedPairingCode struct {
	Code         string `json:"code"`
	ExpiresAt    string `json:"expiresAt"`
	Endpoint     string `json:"endpoint"`
	UsesPassword bool   `json:"usesPassword"`
}

type sharedPairingInvitation struct {
	ServerID string                    `json:"serverId"`
	Host     string                    `json:"host"`
	Port     int                       `json:"port"`
	User     string                    `json:"user"`
	Access   server.SharedTunnelAccess `json:"access"`
	Code     string                    `json:"code"`
	Expiry   time.Time                 `json:"expiry"`
}

func (invite sharedPairingInvitation) connection() server.Connection {
	return server.Connection{ID: invite.ServerID, Host: invite.Host, Port: invite.Port, SSHUser: invite.User}
}

func (invite sharedPairingInvitation) endpoint() string {
	return invite.User + "@" + net.JoinHostPort(invite.Host, strconv.Itoa(invite.Port))
}

func encodeSharedPairing(invite sharedPairingInvitation) (string, error) {
	raw, err := json.Marshal(invite)
	if err != nil {
		return "", err
	}
	value := sharedPairingPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if len(value) > maxSharedPairingLength {
		return "", errors.New("共享工作区配对信息过长")
	}
	return value, nil
}

func decodeSharedPairing(value string, now time.Time) (sharedPairingInvitation, error) {
	value = strings.TrimSpace(value)
	data, ok := strings.CutPrefix(value, sharedPairingPrefix)
	if !ok || len(value) > maxSharedPairingLength {
		return sharedPairingInvitation{}, errors.New("请粘贴完整的 iDeploy 设备配对信息")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(data)
	var invite sharedPairingInvitation
	if err != nil || json.Unmarshal(raw, &invite) != nil || invite.ServerID == "" {
		return sharedPairingInvitation{}, errors.New("设备配对信息无效")
	}
	if decoded, err := hex.DecodeString(invite.Code); err != nil || len(decoded) != 24 {
		return sharedPairingInvitation{}, errors.New("设备配对信息无效")
	}
	if !invite.Expiry.After(now) {
		return sharedPairingInvitation{}, errors.New("设备配对信息已过期，请重新生成")
	}
	if err := server.ValidateSharedTunnelEndpoint(invite.connection()); err != nil {
		return sharedPairingInvitation{}, err
	}
	if err := invite.Access.Validate(); err != nil {
		return sharedPairingInvitation{}, err
	}
	return invite, nil
}

func (s *SystemService) sharedServerAccess(ctx context.Context, serverID string) (server.Connection, string, error) {
	servers, err := s.serverStore()
	if err != nil {
		return server.Connection{}, "", err
	}
	connection, err := servers.Get(ctx, serverID)
	if err != nil {
		return server.Connection{}, "", err
	}
	token, err := server.LoadPassword(ctx, server.SharedServerTokenCredentialRef(serverID))
	if err != nil {
		return server.Connection{}, "", errors.New("此设备没有共享服务令牌，请先部署服务或完成设备配对")
	}
	return connection, token, nil
}

func loadSharedTunnelAccess(ctx context.Context, serverID string) (server.SharedTunnelAccess, error) {
	value, err := server.LoadPassword(ctx, server.SharedTunnelCredentialRef(serverID))
	if err != nil {
		return server.SharedTunnelAccess{}, err
	}
	var access server.SharedTunnelAccess
	if json.Unmarshal([]byte(value), &access) != nil {
		return server.SharedTunnelAccess{}, errors.New("本机保存的共享工作区 SSH 凭据无效")
	}
	return access, access.Validate()
}

func (s *SystemService) NewSharedPairingCode() (SharedPairingCode, error) {
	s.sharedWriteMu.Lock()
	defer s.sharedWriteMu.Unlock()
	ctx, cancel := s.credentialTimeout(55 * time.Second)
	defer cancel()
	status, err := s.GetSharedWorkspaceStatus()
	if err != nil {
		return SharedPairingCode{}, err
	}
	if status.Mode != "shared" {
		return SharedPairingCode{}, errors.New("此设备尚未加入共享工作区")
	}
	connection, token, err := s.sharedServerAccess(ctx, status.ServerID)
	if err != nil {
		return SharedPairingCode{}, err
	}
	if err := server.ValidateSharedTunnelEndpoint(connection); err != nil {
		return SharedPairingCode{}, err
	}
	access, err := loadSharedTunnelAccess(ctx, connection.ID)
	if errors.Is(err, server.ErrCredentialUnavailable) {
		access, err = preparePairingTunnel(ctx, connection)
	}
	if err != nil {
		return SharedPairingCode{}, err
	}
	client := sharedworkspace.NewTunnelClient(connection, token, access)
	code, expiry, err := client.NewPairing(ctx)
	if err != nil {
		return SharedPairingCode{}, err
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return SharedPairingCode{}, errors.New("共享服务返回了无效的配对有效期")
	}
	invite := sharedPairingInvitation{
		ServerID: connection.ID, Host: connection.Host, Port: connection.Port, User: connection.SSHUser,
		Access: access, Code: code, Expiry: expiresAt,
	}
	text, err := encodeSharedPairing(invite)
	return SharedPairingCode{Code: text, ExpiresAt: expiry, Endpoint: invite.endpoint(), UsesPassword: access.Password != ""}, err
}

func preparePairingTunnel(ctx context.Context, connection server.Connection) (server.SharedTunnelAccess, error) {
	keys, err := server.TrustedSharedTunnelHostKeys(ctx, connection)
	if err != nil {
		return server.SharedTunnelAccess{}, err
	}
	if connection.AuthMethod == server.AuthMethodPassword {
		password, err := server.LoadPassword(ctx, connection.CredentialRef)
		if err != nil {
			return server.SharedTunnelAccess{}, errors.New("共享服务器的 SSH 密码不可用，请检查保存的连接凭据")
		}
		access := server.SharedTunnelAccess{Password: password, HostKeys: keys}
		return access, access.Validate()
	}
	ref := server.SharedTunnelIssuerCredentialRef(connection.ID)
	privateKey, err := server.LoadPassword(ctx, ref)
	if errors.Is(err, server.ErrCredentialUnavailable) {
		privateKey, err = server.NewSharedTunnelKey()
		if err == nil {
			// Keep the key across retries so repeating a generation never adds a new
			// authorization after an uncertain SSH result.
			err = server.SavePassword(ctx, ref, privateKey)
		}
	}
	if err != nil {
		return server.SharedTunnelAccess{}, err
	}
	access := server.SharedTunnelAccess{PrivateKey: privateKey, HostKeys: keys}
	if err := access.Validate(); err != nil {
		return server.SharedTunnelAccess{}, err
	}
	if err := server.NewRemote().AuthorizeSharedTunnel(ctx, connection, access); err != nil {
		return server.SharedTunnelAccess{}, err
	}
	return access, nil
}

func (s *SystemService) JoinSharedWorkspace(pairingInfo, deviceName string) (SharedMigrationResult, error) {
	invite, err := decodeSharedPairing(pairingInfo, time.Now())
	if err != nil {
		return SharedMigrationResult{}, err
	}
	deviceName = strings.TrimSpace(deviceName)
	if deviceName == "" || len(deviceName) > 80 {
		return SharedMigrationResult{}, errors.New("请输入有效的设备名称")
	}

	s.sharedWriteMu.Lock()
	defer s.sharedWriteMu.Unlock()
	ctx, cancel := s.credentialTimeout(3 * time.Minute)
	defer cancel()
	status, err := s.GetSharedWorkspaceStatus()
	if err != nil {
		return SharedMigrationResult{}, err
	}
	if status.Mode != "local" {
		return SharedMigrationResult{}, errors.New("此设备已有共享工作区状态")
	}
	snapshot, err := sharedworkspace.Export(ctx, s.db)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	var bootstrapID string
	if len(snapshot.Records) != 0 {
		record := snapshot.Records[0]
		if len(snapshot.Records) != 1 || record.Kind != "r.servers" || !invitationMatchesServer(invite, record.Data) {
			return SharedMigrationResult{}, errors.New("此设备已有本机工作区数据。请使用空白工作区，或仅保留与配对信息匹配的服务器连接")
		}
		bootstrapID = record.ID
	}

	connection := invite.connection()
	bootstrapClient := sharedworkspace.NewTunnelClient(connection, "", invite.Access)
	deviceID, token, err := bootstrapClient.RedeemPairing(ctx, invite.Code, deviceName)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	if deviceID == "" || token == "" {
		return SharedMigrationResult{}, errors.New("共享服务返回了不完整的设备凭据")
	}
	client := sharedworkspace.NewTunnelClient(connection, token, invite.Access)
	joined := false
	defer func() {
		if !joined {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = client.RevokeDevice(cleanup, deviceID)
		}
	}()
	config, err := client.GetVault(ctx)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	key, err := sharedworkspace.VaultKey(config)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	changes, cursor, err := readPairingChanges(ctx, client, invite)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	access, err := json.Marshal(invite.Access)
	if err != nil {
		return SharedMigrationResult{}, err
	}
	writeCredentials, err := credentialstore.PrepareWrites(ctx, map[string]string{
		server.SharedServerTokenCredentialRef(invite.ServerID): token,
		server.SharedTunnelCredentialRef(invite.ServerID):      string(access),
		server.SharedVaultKeyCredentialRef(invite.ServerID):    base64.StdEncoding.EncodeToString(key),
	})
	if err != nil {
		return SharedMigrationResult{}, err
	}
	if err := sharedworkspace.JoinChanges(ctx, s.db, changes, cursor, bootstrapID, invite.ServerID, deviceID, writeCredentials); err != nil {
		return SharedMigrationResult{}, err
	}
	joined = true
	s.mu.Lock()
	s.vaultKey = key
	s.mu.Unlock()
	joinedStatus, err := s.GetSharedWorkspaceStatus()
	return SharedMigrationResult{Status: joinedStatus, Count: len(changes)}, err
}

func readPairingChanges(ctx context.Context, client *sharedworkspace.Client, invite sharedPairingInvitation) ([]sharedworkspace.Change, int64, error) {
	var changes []sharedworkspace.Change
	var cursor int64
	var serverRecord sharedworkspace.Change
	for {
		page, err := client.Changes(ctx, cursor)
		if err != nil {
			return nil, 0, err
		}
		changes = append(changes, page.Items...)
		if len(changes) > 5000 || page.HasMore && page.NextCursor <= cursor {
			return nil, 0, errors.New("共享服务返回了超出初始化范围的变更")
		}
		for _, change := range page.Items {
			if change.Kind == "r.servers" && change.ID == invite.ServerID && change.Revision > serverRecord.Revision {
				serverRecord = change
			}
		}
		cursor = page.NextCursor
		if !page.HasMore {
			break
		}
	}
	if serverRecord.Deleted || !invitationMatchesServer(invite, serverRecord.Data) {
		return nil, 0, errors.New("共享工作区中的服务器与配对信息不一致，请重新生成配对信息")
	}
	return changes, cursor, nil
}

func invitationMatchesServer(invite sharedPairingInvitation, data []byte) bool {
	var record struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		User string `json:"ssh_user"`
	}
	return json.Unmarshal(data, &record) == nil && record.Host == invite.Host && record.Port == invite.Port && record.User == invite.User
}
