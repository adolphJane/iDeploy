package deployment

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"ideploy/internal/platform/environment"
)

type DesiredState string

type BuildMode string

const (
	BuildLocal  BuildMode = "local"
	BuildRemote BuildMode = "remote"
)

func (mode BuildMode) Valid() bool { return mode == BuildLocal || mode == BuildRemote }

const (
	DesiredRunning DesiredState = "running"
	DesiredStopped DesiredState = "stopped"
)

type Target struct {
	ComposeRuntimePath         string
	Environment                string
	DatabaseConnectionID       string
	BuildMode                  BuildMode
	WorkloadKind               string
	WorkloadName               string
	ID                         string
	ProjectID                  string
	ServerID                   string
	DesiredState               DesiredState
	ContainerPorts             []string
	RestartPolicy              string
	EnvironmentRevision        int64
	AppliedEnvironmentRevision int64
	CreatedAt                  time.Time
	UpdatedAt                  time.Time
}

type Input struct {
	ComposeRuntimePath   *string
	Environment          string
	DatabaseConnectionID *string
	BuildMode            BuildMode
	WorkloadKind         string
	WorkloadName         string
	ProjectID            string
	ServerID             string
	ContainerPorts       []string
	RestartPolicy        string
}

type ReleaseStatus string

const (
	ReleaseQueued    ReleaseStatus = "queued"
	ReleasePreparing ReleaseStatus = "preparing"
	ReleaseBuilding  ReleaseStatus = "building"
	ReleasePushing   ReleaseStatus = "pushing"
	ReleasePulling   ReleaseStatus = "pulling"
	ReleaseDeploying ReleaseStatus = "deploying"
	ReleaseChecking  ReleaseStatus = "checking"
	ReleaseSucceeded ReleaseStatus = "succeeded"
	ReleaseFailed    ReleaseStatus = "failed"
	ReleaseCanceled  ReleaseStatus = "canceled"
)

type Release struct {
	PromotedFromID      string
	ImageTag            string
	BuildMode           BuildMode
	SourceCommit        string
	DeliveryRef         string
	DeliveryCommit      string
	DeliveryDigest      string
	RemoteJobID         string
	ID                  string
	DeploymentID        string
	RegistryID          string
	JobID               string
	Action              string
	Version             string
	ImageRef            string
	SourceRevision      string
	Manifest            string
	manifestEnvelope    string
	RollbackToID        string
	Status              ReleaseStatus
	Detail              string
	EnvironmentRevision int64
	CreatedAt           time.Time
	FinishedAt          *time.Time
}

const (
	EnvironmentKindPlain  = "plain"
	EnvironmentKindSecret = "secret"
)

type EnvironmentVariable struct {
	ID            string
	DeploymentID  string
	Name          string
	Kind          string
	PlainValue    string
	CredentialRef string
	BuildSecret   bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type EnvironmentChange struct {
	ID            string
	Name          string
	Kind          string
	PlainValue    string
	CredentialRef string
	BuildSecret   bool
}

var environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func ValidateEnvironmentName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !environmentNamePattern.MatchString(name) {
		return "", errors.New("环境变量名称必须以字母或下划线开头，且只能包含字母、数字和下划线")
	}
	return name, nil
}

func NewEnvironmentVariableID() (string, error) { return newID() }

type ReleaseInput struct {
	PromotedFromID         string
	SourceRevision         string
	ExpectedPolicyRevision *int64
	PolicySourceID         string
	BuildMode              BuildMode
	DeploymentID           string
	RegistryID             string
	Action                 string
	Version                string
	ImageRef               string
	Manifest               string
	RollbackToID           string
	AllowRetry             bool
	AllowResume            bool
}

func (input Input) Validate() (Input, error) {
	var err error
	input.Environment, err = environment.Normalize(input.Environment)
	if err != nil {
		return input, err
	}
	if input.BuildMode == "" {
		input.BuildMode = BuildLocal
	}
	if !input.BuildMode.Valid() {
		return input, errors.New("不支持的构建位置")
	}
	input.WorkloadName = strings.TrimSpace(input.WorkloadName)
	if input.ComposeRuntimePath != nil {
		file := strings.TrimSpace(*input.ComposeRuntimePath)
		if file != "" && input.WorkloadKind == "compose" {
			file = path.Clean(file)
			if len(file) > 512 || file == "." || file == ".." || path.IsAbs(file) || strings.HasPrefix(file, "../") || strings.ContainsAny(file, "\\\x00\r\n") {
				return input, errors.New("Compose 运行文件必须是项目内的相对路径")
			}
		} else {
			file = ""
		}
		input.ComposeRuntimePath = &file
	}
	if input.WorkloadKind != "container" && input.WorkloadKind != "compose" {
		return input, errors.New("请选择容器或 Compose 项目")
	}
	if input.WorkloadName == "" || len(input.WorkloadName) > 128 || strings.ContainsAny(input.WorkloadName, "\r\n\t") {
		return input, errors.New("请填写明确的远端工作负载名称")
	}
	if input.WorkloadKind == "container" && !containerNamePattern.MatchString(input.WorkloadName) {
		return input, errors.New("容器名称只能包含字母、数字、点、下划线和短横线")
	}
	if input.WorkloadKind == "compose" && !composeNamePattern.MatchString(input.WorkloadName) {
		return input, errors.New("Compose 项目名称必须以小写字母或数字开头，且只能包含小写字母、数字、短横线和下划线")
	}
	input.ProjectID = strings.TrimSpace(input.ProjectID)
	input.ServerID = strings.TrimSpace(input.ServerID)
	if input.ProjectID == "" || input.ServerID == "" {
		return input, errors.New("project and server are required")
	}
	if len(input.ProjectID) > 128 || len(input.ServerID) > 128 {
		return input, errors.New("project or server identifier is too long")
	}
	if input.RestartPolicy == "" {
		input.RestartPolicy = "unless-stopped"
	}
	switch input.RestartPolicy {
	case "no", "always", "unless-stopped", "on-failure":
	default:
		return input, errors.New("不支持的容器重启策略")
	}
	if input.WorkloadKind == "compose" {
		input.ContainerPorts = nil
	}
	if len(input.ContainerPorts) > 32 {
		return input, errors.New("端口映射不能超过 32 条")
	}
	for index, port := range input.ContainerPorts {
		port = strings.TrimSpace(port)
		if !portPattern.MatchString(port) {
			return input, fmt.Errorf("端口映射 %q 格式无效，请使用外部端口 8080，或完整映射 8080:80 / 127.0.0.1:8080:80", port)
		}
		input.ContainerPorts[index] = port
	}
	return input, nil
}

var portPattern = regexp.MustCompile(`^(?:(?:(?:\d{1,3}\.){3}\d{1,3}:)?\d{1,5}:\d{1,5}|\d{1,5})(?:/(?:tcp|udp))?$`)
var containerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var composeNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)

func newID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate deployment target id: %w", err)
	}
	return hex.EncodeToString(bytes), nil
}

func formatTime(value time.Time) string         { return value.UTC().Format(time.RFC3339Nano) }
func parseTime(value string) (time.Time, error) { return time.Parse(time.RFC3339Nano, value) }
