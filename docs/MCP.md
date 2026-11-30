# iDeploy MCP Server

iDeploy 内置本地 MCP Server，供 Codex 和其他支持 stdio MCP 的本机 AI 客户端查询部署配置、执行发布操作并跟踪任务。MCP Server 与桌面应用和 CLI 复用同一个数据库、加密凭据存储、`SystemService` 与持久化 Job Runner。

桌面应用启动后会自动打开本机控制通道，并在顶部菜单栏驻留。可在「设置 → 终端集成」启用「登录后启动」，使登录 macOS 后发布 Runtime 自动就绪。MCP 协议仍由客户端通过 stdio 启动连接；客户端首次配置一次即可，桌面端无需再手动开启 MCP 开关。

## 启动方式

MCP Server 编译在 iDeploy 的 Go 后台程序中，不需要安装额外守护进程。可使用应用包内的 `iDeploy.app/Contents/MacOS/iDeployBackend` 路径，或安装终端命令后使用：

```bash
ideploy mcp
```

该命令使用标准输入和标准输出传输 MCP JSON-RPC 消息。标准输出只包含协议消息；运行日志写入标准错误。

使用 Codex 注册：

```bash
codex mcp add ideploy -- /usr/local/bin/ideploy mcp
codex mcp list
```

其他 MCP 客户端可使用等价配置：

```json
{
  "mcpServers": {
    "ideploy": {
      "command": "/usr/local/bin/ideploy",
      "args": ["mcp"]
    }
  }
}
```

## 工具

- `list_service_templates` 列出基础服务模板。
- `list_service_instances` 列出服务的环境、节点、版本和观测状态。
- `get_service_instance` 按 `service_id` 查看实例详情、应用账号名称和关联部署。
- `inspect_service_runtime` 按 `service_id` 查看自部署实例实际运行的镜像和数据挂载。
- 已绑定服务的应用通过现有发布预检核对目标环境的服务连通性和认证。服务模板部署和账号配置从桌面端完成。


只读工具：

- `get_version`
- `doctor`
- `list_projects`
- `list_servers`
- `get_server_agent_status`（Agent 状态、版本和 CPU／内存／存储指标）
- `list_domains`
- `list_internal_ingresses`（查看内部 HTTPS 入口绑定的域名、服务器及就绪状态）
- `list_domain_hosts`
- `list_dns_records`（从已连接的 DNS 服务商实时读取）
- `list_remote_containers`
- `inspect_deployment_runtime`
- `list_deployment_environment`
- `get_container_logs`
- `check_port_availability`
- `list_registries`
- `get_build_proxy_settings`
- `get_operation`
- `list_deployments`
- `get_deployment`
- `preflight_deployment`
- `get_preflight_progress`
- `list_releases`
- `list_jobs`
- `get_job`
- `wait_job`

本地配置写入工具（不会自动发布，也不会修改远程环境）：

- `create_project`
- `update_project`
- `validate_project`
- `create_deployment`
- `update_deployment`
- `update_deployment_environment`
- `request_deployment_secret_input`
- `clone_deployment`
- `configure_build_proxy`

会改变远程环境的工具：

- `publish_deployment`
- `retry_release`
- `rollback_deployment`
- `start_deployment`
- `stop_deployment`
- `restart_deployment`
- `cancel_job`
- `install_server_agent`
- `update_server_agent`
- `uninstall_server_agent`（要求 `confirm=true`）

会删除本地配置、但不会删除源码、镜像或远程工作负载的工具：

- `delete_project`
- `delete_deployment`

远程变更工具带有 MCP destructive/open-world 标记，并在说明中要求 AI 仅在用户明确要求具体操作后调用。创建和更新配置标记为非破坏性的本地写入。删除工具只删除 iDeploy 本地配置，要求 `confirm=true`。Registry 和 SSH 凭据不会作为工具参数或结果返回。`list_deployment_environment` 会返回普通变量值。秘密变量仅返回名称、类型和 `configured` 状态。`request_deployment_secret_input` 会在本机打开隐藏输入框，输入值加密保存。

Agent 安装、更新和卸载会返回任务 ID，可用 `get_job` 或 `wait_job` 跟踪。卸载会删除远端 Agent 和本机配对凭据，保留现有容器与证书。域名与 DNS 工具目前只提供查询，DNS 记录编辑、证书申请和入口代理变更仍由桌面端执行。项目 Dockerfile／Compose 可能包含明文凭据，MCP 暂不提供文件原文的读取与编辑工具。

`preflight_deployment` 还需传入与下一次发布相同的 `domain`、`path`、`container_port`，多个后端共用端口时传入 `service_name`。可传入唯一 `request_id`，检查运行期间使用同一 ID 调用 `get_preflight_progress` 获取进度。发布前检查最多等待 3 分钟；进度完成后仅短时间保留。

配置写入可提供调用方生成的 `request_id`（8 到 128 个安全字符）。同一个请求不确定是否完成时，必须复用原 `request_id`，不能生成新 ID；iDeploy 会返回已保存的首次结果。收到 `operation_pending` 或本地控制连接超时后，调用 `get_operation` 查询最终状态。

### 使用已有 HTTPS 入口完成新项目配置

MCP 客户端可以按以下顺序完成新项目的接入和发布：

1. 先在桌面端“设置 → 应用入口”配置目标服务器的 HTTPS 入口。然后调用 `list_servers` 和 `list_registries`，让用户选择目标服务器与镜像仓库。
2. 收集项目来源和构建配置，调用 `create_project`。本地项目使用 `source_kind=local` 并提供 iDeploy 所在机器可访问的绝对路径；Git 项目使用 `source_kind=git` 并提供仓库地址、引用类型和引用值。
3. 使用返回的项目 ID、服务器 ID、工作负载类型与名称调用 `create_deployment`。双环境目标通过 `environment` 传入 `test` 或 `production`，使用不同服务器。`database_connection_id` 可绑定桌面端保存的同环境数据库连接。
4. 如有需要，使用 `update_deployment_environment` 配置普通运行变量；数据库密码、令牌等秘密使用 `request_deployment_secret_input` 让用户在本机隐藏输入框中填写。
5. 用部署 ID、仓库 ID，以及已就绪入口的 `domain`、单级 `path`、应用 `container_port` 调用 `preflight_deployment` 和 `publish_deployment`。

发布路径会以 `IDEPLOY_BASE_PATH`（例如 `/demo/`）传给单容器 Docker 构建参数与运行环境。Compose 可在构建时通过同名变量引用，并须在 Compose 文件中显式传给服务。项目需要据此配置前端资源、路由和 API 路径；详见 [内部应用入口](INTERNAL_INGRESS.md)。

发布前建议调用 `preflight_deployment`。它会检查项目文件、基础镜像 manifest、构建代理、仓库凭据、SSH/Docker、目标架构、容器名称和远程端口占用，并在端口冲突时返回候选端口。`publish_deployment` 也会在开始构建前再次阻止已知的主机端口冲突。修改现有配置时使用 `update_project` 或 `update_deployment`，未提供的字段保持不变；`validate_project` 可重新扫描本地项目构建文件，`clone_deployment` 可继承现有配置并为另一服务器/工作负载创建无发布历史的新部署。

失败或取消的发布可用 `retry_release` 按原版本重试：构建或推送前失败时会重新构建；已经记录不可变镜像 Digest 或 Compose 快照时，会直接复用该制品继续拉取与远程部署，不重新构建，也不覆盖同一 Tag。成功版本仍不可覆盖。

CLI 提供对应的单容器运行配置命令：

```bash
ideploy deployment env list <deployment-id>
ideploy deployment env set <deployment-id> DB_MODE=mysql DATABASE_PORT=3306
ideploy deployment env remove <deployment-id> OLD_VARIABLE
ideploy deployment env set-secret <deployment-id> DATABASE_PASSWORD
```

`set-secret` 会打开本机隐藏输入框，秘密不会出现在命令行参数或终端历史中。

普通容器发布在服务器上先按不可变 Digest 拉取和校验制品，再创建本地运行标签并用于启动。默认环境使用 `repository:version`，测试和线上环境分别使用带部署 ID 的镜像标签。这样发布记录和回滚仍由 Digest 保证确定性，而 `docker ps` 的 IMAGE 列会显示可读的仓库与版本。容器同时记录 `com.ideploy.pinned-image`、`com.ideploy.version` 和 `com.ideploy.release-id` 标签；运行标签在目标服务器上从锁定的 Digest 重建。Compose 仍使用锁定 Digest 的 Compose 快照。测试和线上环境的每个 Compose 构建服务都使用 `${IMAGE_TAG}` 作为镜像标签。

单容器运行变量在发布或 `restart_deployment` 时通过 SSH 标准输入写入权限为 `0600` 的远程临时 env 文件，并由 `docker run --env-file` 注入；容器创建完成后立即删除临时文件。单容器重启是受控重建，健康检查失败会恢复原容器。Compose 环境变量暂不由此能力管理。

单容器发布需要项目具有 `dockerfile_path` 和不含 Tag/Digest 的 `image_repository`；本地项目未显式填写 Dockerfile 时会尝试自动检测。Compose 发布需要 `compose_path`，且 Compose 的 `image` 配置应使用 `${IMAGE_TAG}`。构建上下文、Dockerfile 和 Compose 文件路径均相对于项目根目录。

创建本地项目示例：

```json
{
  "name": "orders-api",
  "description": "订单服务",
  "source_kind": "local",
  "local_path": "/absolute/path/to/orders-api",
  "context_path": ".",
  "dockerfile_path": "Dockerfile",
  "image_repository": "registry.example.com/team/orders-api"
}
```

创建 Git 项目示例：

```json
{
  "name": "orders-api",
  "source_kind": "git",
  "repository_url": "git@example.com:team/orders-api.git",
  "ref_kind": "branch",
  "ref_value": "main",
  "context_path": ".",
  "dockerfile_path": "Dockerfile",
  "image_repository": "registry.example.com/team/orders-api"
}
```

创建部署配置示例：

```json
{
  "project_id": "project-id",
  "server_id": "server-id",
  "workload_kind": "container",
  "workload_name": "orders-api",
  "container_ports": ["8080:8080"],
  "restart_policy": "unless-stopped"
}
```

### 统一使用构建镜像代理

`configure_build_proxy` 保存全局 BuildKit 代理策略，之后由桌面端、CLI 或 MCP 发起的发布都会自动继承，无需修改 `publish_deployment` 参数。规则把基础镜像的上游 Registry 映射到 Harbor Proxy Cache 项目：

```json
{
  "mode": "required",
  "rules": [
    {
      "upstream": "docker.io",
      "mirror": "harbor.example.com/proxy-dockerhub"
    },
    {
      "upstream": "ghcr.io",
      "mirror": "harbor.example.com/proxy-ghcr"
    }
  ]
}
```

策略说明：

- `disabled`：不创建专用 Builder，保持 Docker 当前行为。
- `preferred`：优先使用 iDeploy 专用 BuildKit Builder，初始化失败时记录原因并回退默认 Builder。
- `required`：专用 Builder、代理认证或启动失败时终止发布。

代理地址使用 `host/proxy-project` 格式，不包含 `http://`、Tag 或 Digest。iDeploy 会复用相同主机下已保存的 Registry/Keychain 凭据进行登录。Harbor Proxy Cache 项目只能用于基础镜像拉取；发布产物仍需推送到普通 Harbor/OCI 项目。

发布示例参数：

```json
{
  "deployment_id": "deployment-id",
  "registry_id": "registry-id",
  "domain": "apps.example.com",
  "path": "demo",
  "container_port": 8080,
  "version": "v1.2.3",
  "wait": true,
  "timeout_seconds": 1800
}
```

`wait` 默认为 `true`。AI 不应在发布调用超时后直接重试，而应先通过 `list_jobs` 或 `get_job` 判断原任务是否已经创建。

## 运行时模型

- 桌面应用运行时，MCP 通过权限为 `0600` 的当前用户 Unix Socket 调用桌面 Runtime。此时允许 `wait=false`，任务由桌面 Job Runner 持续执行。
- 桌面应用未运行时，MCP 为单次工具调用获取运行锁并启动 Headless Runtime，执行完成后关闭。
- 桌面应用未运行时不允许变更操作使用 `wait=false`，避免工具调用返回后失去任务执行器。
- MCP 进程空闲时不持有数据库或 Runtime 锁，因此不会妨碍桌面应用启动。

## 响应与错误

工具成功和业务失败都返回结构化结果：

```json
{
  "ok": true,
  "data": {},
  "message": "Listed iDeploy deployments."
}
```

```json
{
  "ok": false,
  "code": "not_found",
  "message": "deployment not found"
}
```

参数格式错误由 MCP SDK 的输入 Schema 拒绝；运行时业务错误以 `isError: true` 的工具结果返回，使 AI 可以读取稳定错误码。调用超时最大为 86400 秒。

## 当前安全边界

MCP Server 是当前 macOS 用户的本地 stdio 服务，不监听 TCP 端口。它依赖本机进程权限、Unix Socket 权限和已有 Keychain 访问控制。

工具安全标记用于客户端确认和模型决策，不构成独立的服务端人工审批。当前版本适用于用户主动配置并信任的本机 MCP 客户端；正式环境的强制双阶段审批和发布幂等键仍属于后续加固范围。

### 发布策略与运行验收

使用 `inspect_deployment_runtime` 查看匹配部署的容器版本、镜像 ID、实际挂载与数据目录检查结果。使用 `get_deployment_runtime_policy` 查看当前策略修订，用独立的 `update_deployment_runtime_policy` 调整规则。发布结果可通过 `get_release_runtime_verification` 查看。

`publish_deployment` 支持 `policy_revision` 和 `request_id`。前者对应预检返回的策略修订，后者用于断线后取回原发布 Job。支持 MCP Prompts 的客户端可选择 `ideploy_release`；支持 Agent Skills 的客户端可安装仓库中的 `.agents/skills/ideploy-release`。

完整的策略配置与 IFX 开发机验收步骤见 [发布策略与验收](RELEASE_POLICY.md)。
