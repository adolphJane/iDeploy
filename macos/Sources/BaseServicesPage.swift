import SwiftUI

struct BaseServicesPage: View {
    @EnvironmentObject private var model: AppModel
    @State private var environment = ""
    @State private var kind = ""
    @State private var detail = J(nil)
    @State private var runtime = J(nil)
    @State private var jobs: [J] = []
    @State private var followJob = ""
    @State private var form: J?
    @State private var adding = false
    @State private var registered = false
    @State private var addingAccount = false
    @State private var browseDatabase: J?
    @State private var confirmingRemoval = false
    @State private var installDocker = false
    @State private var probeServer = ""

    private var visible: [J] {
        model.baseServices.filter {
            (environment.isEmpty || $0.deploymentEnvironment == environment) &&
            (kind.isEmpty || $0["kind"].string == kind)
        }
    }
    private var selected: J? { visible.first { $0.id == model.selectedBaseServiceID } }
    private var activeJob: J? { jobs.first { ["queued", "running", "canceling"].contains($0["status"].string) } }

    var body: some View {
        HStack(spacing: 0) {
            listPane
                .frame(width: 290)
            Rectangle().fill(DeployStyle.line).frame(width: 1)
            if let service = selected {
                PageContainer {
                    serviceDetail(service)
                }
            } else {
                EmptyState(title: "选择基础服务", detail: "从模板部署服务，或登记已运行的实例。", symbol: "square.stack.3d.up")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task { await reload() }
        .task(id: selected?.id) {
            detail = J(nil)
            runtime = J(nil)
            jobs = []
            installDocker = false
            probeServer = selected?["nodes"][0]["serverId"].string ?? ""
            if let service = selected { await loadDetail(service.id) }
        }
        .task(id: followJob) {
            let id = followJob
            guard !id.isEmpty else { return }
            while !Task.isCancelled {
                guard let job = try? await NativeBridge.call("GetJob", [id]) else { return }
                if let i = jobs.firstIndex(where: { $0.id == id }) { jobs[i] = job }
                if ["succeeded", "failed", "canceled"].contains(job["status"].string) {
                    await reload()
                    if let service = selected { await loadDetail(service.id) }
                    return
                }
                try? await Task.sleep(nanoseconds: 1_400_000_000)
            }
        }
        .sheet(isPresented: $adding) {
            BaseServiceEditor(existing: nil, registered: registered, defaultEnvironment: environment) { instance, job in
                selectedCreated(instance.id, job)
            }
        }
        .sheet(item: $form) { service in
            BaseServiceEditor(existing: service, registered: service["management"].string == "registered", defaultEnvironment: service.deploymentEnvironment) { instance, _ in
                Task { await reload(); await loadDetail(instance.id) }
            }
        }
        .sheet(isPresented: $addingAccount) {
            if let service = selected {
                BaseServiceAccountEditor(service: service) {
                    Task { await loadDetail(service.id) }
                }
            }
        }
        .sheet(item: $browseDatabase) { instance in
            let registered = instance["management"].string == "registered"
            DatabaseFormView(connection: nil, instance: registered ? nil : instance, registeredService: registered ? instance : nil) { connection in
                model.applySavedDatabaseConnection(connection)
                browseDatabase = nil
                model.section = .databases
            }
        }
        .confirmationDialog("移除基础服务配置？", isPresented: $confirmingRemoval) {
            Button("移除配置", role: .destructive) {
                guard let service = selected else { return }
                Task {
                    if await model.perform("DeleteBaseServiceConfiguration", [service.id], refreshAfter: false) != nil {
                        model.selectedBaseServiceID = ""
                        await reload()
                    }
                }
            }
        } message: {
            Text("此操作移除 iDeploy 的实例配置和凭据。服务器上的服务容器和数据由各自的运维流程管理。")
        }
        .environment(\.colorScheme, .light)
    }

    private var listPane: some View {
        VStack(spacing: 0) {
            HStack {
                WorkspaceListHeader(title: "基础服务", count: visible.count)
                Spacer()
                Menu {
                    Button("从模板部署") { registered = false; adding = true }
                    Button("登记已有服务") { registered = true; adding = true }
                } label: {
                    Label("添加服务", systemImage: "plus")
                        .labelStyle(.iconOnly)
                }
                .accessibilityLabel("添加服务")
                Button { Task { await reload() } } label: { Image(systemName: "arrow.clockwise") }
                    .buttonStyle(DeploySecondaryButtonStyle())
                    .accessibilityLabel("刷新基础服务")
            }
            .padding(14)
            .background(DeployStyle.overviewHeader)
            Rectangle().fill(DeployStyle.line).frame(height: 1)
            HStack {
                Picker("环境", selection: $environment) {
                    Text("全部环境").tag("")
                    Text(DeploymentEnvironmentLabel.name("test")).tag("test")
                    Text(DeploymentEnvironmentLabel.name("production")).tag("production")
                }
                Picker("服务类型", selection: $kind) {
                    Text("全部类型").tag("")
                    ForEach(BaseServiceLabel.kinds, id: \.self) { Text(BaseServiceLabel.name($0)).tag($0) }
                }
            }
            .labelsHidden()
            .padding(10)
            ScrollView {
                LazyVStack(spacing: 4) {
                    ForEach(visible) { service in
                        Button { model.selectedBaseServiceID = service.id } label: {
                            HStack {
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(service["name"].string).font(AppTypography.label).lineLimit(1)
                                    Text(BaseServiceLabel.name(service["kind"].string) + " · " + service.deploymentEnvironmentLabel)
                                        .font(.caption)
                                        .foregroundStyle(DeployStyle.muted)
                                }
                                Spacer()
                                StateBadge(state: BaseServiceLabel.state(service["status"].string))
                            }
                            .padding(10)
                            .background(service.id == model.selectedBaseServiceID ? DeployStyle.overviewHeader : Color.clear,
                                        in: RoundedRectangle(cornerRadius: AppRadius.small))
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.horizontal, 8)
            }
        }
        .background(DeployStyle.canvas)
    }

    @ViewBuilder
    private func serviceDetail(_ service: J) -> some View {
        let isDatabase = BaseServiceLabel.isDatabase(service["kind"].string)
        let managed = service["management"].string == "managed"
        let registeredDatabase = isDatabase && !managed
        let zooKeeper = service["kind"].string == "zookeeper"
        VStack(alignment: .leading, spacing: AppSpacing.md) {
            HStack(alignment: .top) {
                SectionHeading(service["name"].string, service.deploymentEnvironmentLabel + " · " + BaseServiceLabel.name(service["kind"].string))
                Spacer()
                StateBadge(state: BaseServiceLabel.state(service["status"].string))
            }
            VStack(alignment: .leading, spacing: 10) {
                SectionHeading("实例", managed ? "自部署" : "登记实例")
                ForEach(service["nodes"].array.indices, id: \.self) { i in
                    let node = service["nodes"][i]
                    let host = model.servers.first(where: { $0.id == node["serverId"].string })
                    HStack {
                        Text(host?["name"].string ?? "服务节点")
                        Spacer()
                        Text(BaseServiceLabel.endpoint(node)).textSelection(.enabled)
                    }
                }
                if !service["version"].string.isEmpty { Text("版本 " + service["version"].string) }
                if !service["detail"].string.isEmpty { Text(service["detail"].string).foregroundStyle(DeployStyle.muted) }
                if managed {
                    if isDatabase {
                        ManagedDatabaseCredentialButtons(instanceID: service.id)
                    } else {
                        HStack(spacing: AppSpacing.xs) {
                            Text("管理员密码")
                            SavedCredentialEye(title: "管理员密码", reference: SavedCredential("service_admin", service.id))
                        }
                    }
                }
                if managed || (!registeredDatabase && !probeServer.isEmpty) {
                    HStack {
                        if managed {
                            Button(service["status"].string == "ready" ? "应用配置" : "部署实例") { run(service, "deploy") }
                                .buttonStyle(DeployPrimaryButtonStyle())
                            if service["status"].string == "ready" {
                                Button("重启") { run(service, "restart") }.buttonStyle(DeploySecondaryButtonStyle())
                            }
                        }
                        if !isDatabase || service["status"].string == "ready" {
                            Button(zooKeeper ? "检测客户端端口" : "检测连接") { run(service, "check") }
                                .buttonStyle(DeploySecondaryButtonStyle())
                        }
                        if managed {
                            Button("镜像与挂载") {
                                Task { runtime = await model.perform("InspectBaseServiceRuntime", [service.id], refreshAfter: false) ?? J(nil) }
                            }
                            .buttonStyle(DeploySecondaryButtonStyle())
                        }
                    }
                    .disabled(activeJob != nil)
                }
                if managed {
                    Toggle("缺少组件时安装 Docker，授权当前 SSH 用户访问 Docker", isOn: $installDocker)
                        .toggleStyle(.checkbox)
                } else if !registeredDatabase {
                    Picker("检测服务器", selection: $probeServer) {
                        Text("请选择").tag("")
                        ForEach(model.servers) { Text($0["name"].string).tag($0.id) }
                    }
                }
                if !runtime.isNull {
                    Text(runtime["imageRef"].string).font(.caption).textSelection(.enabled)
                    ForEach(runtime["mounts"].array.indices, id: \.self) { i in
                        let mount = runtime["mounts"][i]
                        Text(mount["source"].string + " → " + mount["destination"].string)
                            .font(.caption).textSelection(.enabled)
                    }
                } else if !service["dataDirectory"].string.isEmpty {
                    Text(service["dataDirectory"].string).font(.caption).textSelection(.enabled)
                }
                if registeredDatabase {
                    HStack {
                        Button("添加数据库连接") { browseDatabase = service }
                            .buttonStyle(DeploySecondaryButtonStyle())
                        Menu("更多") {
                            Button("编辑实例") { form = service }
                            Button("移除配置", role: .destructive) { confirmingRemoval = true }
                        }
                    }
                } else if isDatabase && service["status"].string == "ready" {
                    Button("添加浏览连接") { Task { await addDatabaseConnection(service.id) } }
                        .buttonStyle(DeploySecondaryButtonStyle())
                }
            }
            .padding(18)
            .frame(maxWidth: .infinity, alignment: .leading)
            .deployCard(fill: DeployStyle.overviewPanel)
            if !registeredDatabase {
                if !isDatabase { accountsPanel(service) }
                VStack(alignment: .leading, spacing: 8) {
                    SectionHeading("关联应用")
                    if detail["references"].array.isEmpty { Text("尚无绑定").foregroundStyle(DeployStyle.muted) }
                    ForEach(detail["references"].array) { reference in
                        Text(reference["name"].string + " · " + reference.deploymentEnvironmentLabel)
                    }
                }
                .padding(18)
                .frame(maxWidth: .infinity, alignment: .leading)
                .deployCard(fill: DeployStyle.overviewPanel)
                jobsPanel
            }
        }
    }

    private func accountsPanel(_ service: J) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                SectionHeading("应用账号")
                Spacer()
                Button("添加账号") { addingAccount = true }.buttonStyle(DeploySecondaryButtonStyle())
                Menu("更多") {
                    Button("编辑实例") { form = service }
                    Button("移除配置", role: .destructive) { confirmingRemoval = true }
                        .disabled(!detail["references"].array.isEmpty || activeJob != nil)
                }
            }
            if detail["accounts"].array.isEmpty { Text("先添加应用账号，再在项目的部署配置中绑定服务。").foregroundStyle(DeployStyle.muted) }
            ForEach(detail["accounts"].array) { account in
                HStack {
                    Text(BaseServiceLabel.accountName(account))
                    Spacer()
                    Text(BaseServiceLabel.accountDetail(account)).foregroundStyle(DeployStyle.muted)
                    if !account["access"]["anonymous"].bool {
                        SavedCredentialEye(title: "应用账号密码", reference: SavedCredential("service_account", service.id, account.id))
                    }
                }
            }
        }
        .padding(18)
        .frame(maxWidth: .infinity, alignment: .leading)
        .deployCard(fill: DeployStyle.overviewPanel)
    }

    private var jobsPanel: some View {
        VStack(alignment: .leading, spacing: 8) {
            SectionHeading("服务任务")
            if jobs.isEmpty { Text("暂无任务").foregroundStyle(DeployStyle.muted) }
            ForEach(jobs.prefix(10)) { job in
                VStack(alignment: .leading, spacing: 5) {
                    HStack {
                        StateBadge(state: job["status"].string)
                        Text(job["message"].string)
                        Spacer()
                        if ["queued", "running"].contains(job["status"].string) {
                            Button("取消任务") { Task { _ = await model.perform("CancelJob", [job.id], refreshAfter: false) } }
                        }
                    }
                    if ["running", "canceling"].contains(job["status"].string) {
                        ProgressView(value: Double(job["progress"].int), total: 100)
                    }
                    if !job["error"].string.isEmpty { Text(job["error"].string).foregroundStyle(.red) }
                }
            }
        }
        .padding(18)
        .frame(maxWidth: .infinity, alignment: .leading)
        .deployCard(fill: DeployStyle.overviewPanel)
    }

    private func reload() async { await model.loadBaseServices() }

    private func loadDetail(_ id: String) async {
        let value = await model.perform("GetBaseService", [id], refreshAfter: false) ?? J(nil)
        let history = await model.perform("ListBaseServiceJobs", [id], refreshAfter: false)?.array ?? []
        guard selected?.id == id else { return }
        detail = value
        jobs = history
        if let activeJob { followJob = activeJob.id }
    }

    private func run(_ service: J, _ action: String) {
        Task {
            let input: [String: Any] = ["instanceId": service.id, "action": action, "probeServerId": probeServer, "installDocker": installDocker]
            if let job = await model.perform("RunBaseServiceOperation", [input], refreshAfter: false) {
                jobs.insert(job, at: 0)
                followJob = job.id
            }
        }
    }

    private func selectedCreated(_ id: String, _ job: J?) {
        Task {
            environment = ""
            kind = ""
            await reload()
            model.selectedBaseServiceID = id
            if let job {
                jobs.insert(job, at: 0)
                followJob = job.id
            }
        }
    }

    private func addDatabaseConnection(_ id: String) async {
        browseDatabase = await model.perform("ListManagedDatabases", refreshAfter: false)?.array.first { $0.id == id }
    }
}

enum BaseServiceLabel {
    static let kinds = ["postgres", "mysql", "redis", "kafka", "nacos", "zookeeper"]
    static func name(_ kind: String) -> String {
        ["postgres": "PostgreSQL", "mysql": "MySQL", "redis": "Redis", "kafka": "Kafka", "nacos": "Nacos",
         "zookeeper": "ZooKeeper"][kind] ?? kind
    }
    static func isDatabase(_ kind: String) -> Bool { kind == "postgres" || kind == "mysql" }
    static func state(_ status: String) -> String {
        switch status {
        case "draft": "待部署"
        case "deploying": "执行中"
        default: status
        }
    }
    static func endpoint(_ node: J) -> String {
        let host = node["host"].string
        let address = host.contains(":") ? "[\(host)]" : host
        return "\(address):\(node["port"].int)"
    }
    static func accountDetail(_ account: J) -> String {
        let access = account["access"]
        return [access["topic"].string, access["group"].string, access["namespace"].string, access["keyPrefix"].string]
            .filter { !$0.isEmpty }.joined(separator: " · ")
    }
    static func accountName(_ account: J) -> String {
        account["access"]["anonymous"].bool ? "无需认证" : account["username"].string
    }
}

private struct BaseServiceTemplate: Identifiable {
    let id: String
    let name: String
    let version: String
    let port: Int

    init(_ value: J) {
        id = value["kind"].string
        name = value["name"].string
        version = value["version"].string
        port = value["port"].int
    }
}

private struct BaseServiceNodeDraft: Identifiable {
    let id = UUID()
    var serverID = ""
    var host = ""
    var port = ""
    var value: [String: Any] { ["serverId": serverID, "host": host, "port": Int(port) ?? 0] }
}

struct DockerBaseServiceSelection: Identifiable {
    let serverID: String
    let candidate: J
    var id: String { candidate.id }
}

struct BaseServiceEditor: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    let existing: J?
    let registered: Bool
    let dockerSource: DockerBaseServiceSelection?
    let done: (J, J?) -> Void
    @State private var templates: [BaseServiceTemplate] = []
    @State private var templateError: String?
    @State private var kind: String
    @State private var environment: String
    @State private var name: String
    @State private var nodes: [BaseServiceNodeDraft]
    @State private var bindIP = ""
    @State private var dataDirectory = ""
    @State private var databaseID = ""
    @State private var version: String
    @State private var caPEM: String
    @State private var databaseName = "app"
    @State private var appUsername = "app"
    @State private var adminPassword = ""
    @State private var appPassword = ""
    @State private var saveDraft = false
    @State private var installDocker = false
    @State private var working = false
    @State private var saveError: String?
    @State private var dockerState = J(nil)
    @State private var inspectingDocker = false
    @State private var dockerError = ""

    init(existing: J?, registered: Bool, defaultEnvironment: String, dockerSource: DockerBaseServiceSelection? = nil,
         done: @escaping (J, J?) -> Void) {
        self.existing = existing
        self.registered = registered
        self.dockerSource = dockerSource
        self.done = done
        let candidate = dockerSource?.candidate
        _kind = State(initialValue: existing?["kind"].string ?? candidate?["kind"].string ?? (registered ? "kafka" : "postgres"))
        let initialEnvironment = dockerSource == nil && defaultEnvironment.isEmpty ? "test" : defaultEnvironment
        _environment = State(initialValue: existing?.deploymentEnvironment ?? initialEnvironment)
        _name = State(initialValue: existing?["name"].string ?? String((candidate?["name"].string ?? "").prefix(80)))
        _version = State(initialValue: existing?["version"].string ?? candidate?["version"].string ?? "")
        _caPEM = State(initialValue: existing?["caPem"].string ?? "")
        let endpoints = candidate?["endpoints"].array ?? []
        let endpoint = endpoints.count == 1 ? endpoints.first : nil
        _nodes = State(initialValue: existing?["nodes"].array.map {
            BaseServiceNodeDraft(serverID: $0["serverId"].string, host: $0["host"].string, port: $0["port"].string)
        } ?? [BaseServiceNodeDraft(serverID: dockerSource?.serverID ?? "", host: endpoint?["host"].string ?? "",
                                   port: endpoint?["port"].string ?? "")])
    }

    private var database: Bool { !registered && BaseServiceLabel.isDatabase(kind) }
    private var template: BaseServiceTemplate? { templates.first { $0.id == kind } }
    private var targetServerID: String { nodes.first?.serverID ?? "" }
    private var privateAddresses: [String] { dockerState["privateIps"].array.map(\.string) }
    private var title: String {
        if existing != nil { return "编辑服务实例" }
        if dockerSource != nil { return "从容器登记基础服务" }
        return registered ? "登记已有服务" : "从模板部署"
    }
    private var submitTitle: String {
        if working { return dockerSource == nil ? "正在保存…" : "正在登记…" }
        if dockerSource != nil { return "登记" }
        return registered || saveDraft || existing != nil ? "保存" : "部署"
    }
    private var canSave: Bool {
        guard !working && !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
        if existing != nil && !registered { return true }
        guard existing != nil || template != nil || dockerSource != nil, let node = nodes.first else { return false }
        if dockerSource != nil && (environment.isEmpty || (Int(node.port) ?? 0) < 1) { return false }
        let minimumPort = database ? 1 : 0
        let maximumPort = kind == "nacos" ? 64535 : 65535
        guard nodes.allSatisfy({ $0.port.isEmpty || (minimumPort...maximumPort).contains(Int($0.port) ?? -1) }) else { return false }
        if registered { return nodes.allSatisfy { !$0.host.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty } }
        guard !node.serverID.isEmpty, !bindIP.isEmpty else { return false }
        if database {
            return (16...256).contains(adminPassword.utf8.count) && (16...256).contains(appPassword.utf8.count)
                && adminPassword != appPassword && !databaseName.isEmpty && !appUsername.isEmpty
        }
        return !node.host.isEmpty && (kind != "nacos" || !databaseID.isEmpty)
    }

    var body: some View {
        VStack(spacing: 0) {
            SectionHeading(title)
                .padding(AppSpacing.lg)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(DeployStyle.overviewHeader)
            ScrollView {
                VStack(alignment: .leading, spacing: AppSpacing.md) {
                    instanceFields
                    if template != nil || dockerSource != nil || (existing != nil && registered) {
                        networkFields
                        if registered { registrationFields } else { deploymentFields }
                    }
                }
                .padding(AppSpacing.lg)
            }
            if let saveError {
                Label(saveError, systemImage: "exclamationmark.circle")
                    .font(AppTypography.body)
                    .foregroundStyle(AppColors.danger)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, AppSpacing.lg)
                    .padding(.vertical, AppSpacing.xs)
            }
            Divider()
            HStack {
                if existing == nil && !registered {
                    Toggle("保存为草稿", isOn: $saveDraft)
                        .toggleStyle(.checkbox)
                }
                Spacer()
                if working {
                    ProgressView().controlSize(.small).accessibilityHidden(true)
                }
                Button("取消") { dismiss() }
                    .buttonStyle(DeploySecondaryButtonStyle())
                    .keyboardShortcut(.cancelAction)
                Button(submitTitle) {
                    Task { await save() }
                }
                .buttonStyle(DeployPrimaryButtonStyle())
                .keyboardShortcut(.defaultAction)
                .disabled(!canSave)
                .opacity(canSave ? 1 : 0.5)
            }
            .padding(.horizontal, AppSpacing.lg)
            .padding(.vertical, AppSpacing.sm)
            .background(DeployStyle.overviewPanel)
        }
        .frame(width: 610, height: 560)
        .background(DeployStyle.canvas)
        .foregroundStyle(DeployStyle.ink)
        .groupBoxStyle(DeployGroupBoxStyle())
        .tint(DeployStyle.green)
        .environment(\.colorScheme, .light)
        .task {
            if dockerSource == nil && (existing == nil || registered) { await loadTemplates() }
        }
        .task(id: targetServerID) { await inspectTargetServer(targetServerID) }
        .onChange(of: kind) { _ in
            if nodes.count > 1 { nodes = [nodes[0]] }
            nodes[0].port = ""
            databaseID = ""
        }
        .onChange(of: environment) { _ in databaseID = "" }
    }

    private var instanceFields: some View {
        GroupBox("实例配置") {
            VStack(alignment: .leading, spacing: AppSpacing.sm) {
                if existing == nil {
                    HStack(alignment: .top, spacing: AppSpacing.md) {
                        field(registered ? "服务类型" : "模板") {
                            if dockerSource != nil {
                                Text(BaseServiceLabel.name(kind)).accessibilityLabel("服务类型 \(BaseServiceLabel.name(kind))")
                            } else if !templates.isEmpty {
                                Picker(registered ? "服务类型" : "模板", selection: $kind) {
                                    ForEach(templates) { option in
                                        Text(registered ? option.name : "\(option.name) \(option.version)").tag(option.id)
                                    }
                                }
                            } else if let templateError {
                                Text(templateError).font(AppTypography.caption).foregroundStyle(DeployStyle.muted)
                                Button("重新读取") { Task { await loadTemplates() } }
                            } else {
                                ProgressView("正在读取模板…").controlSize(.small)
                            }
                        }
                        field("环境") {
                            Picker("环境", selection: $environment) {
                                if dockerSource != nil { Text("选择部署环境").tag("") }
                                Text(DeploymentEnvironmentLabel.name("test")).tag("test")
                                Text(DeploymentEnvironmentLabel.name("production")).tag("production")
                            }
                        }
                    }
                }
                textField("实例名称", text: $name)
                if let dockerSource {
                    Text(dockerSource.candidate["image"].string)
                        .font(AppTypography.monospaced)
                        .foregroundStyle(DeployStyle.muted)
                        .textSelection(.enabled)
                }
            }
        }
    }

    private var networkFields: some View {
        GroupBox(registered ? "服务节点" : "部署目标与访问地址") {
            VStack(alignment: .leading, spacing: AppSpacing.sm) {
                ForEach($nodes) { $node in
                    let dockerNode = dockerSource != nil && node.id == nodes.first?.id
                    let serverLabel = dockerNode ? "来源服务器" : registered ? "关联服务器（可选）" : "目标服务器"
                    field(serverLabel) {
                        Picker(serverLabel, selection: $node.serverID) {
                            Text(registered ? "未关联" : "选择服务器").tag("")
                            ForEach(model.servers) { Text($0["name"].string).tag($0.id) }
                        }
                        .disabled(dockerNode)
                    }
                    if !registered {
                        HStack(alignment: .top, spacing: AppSpacing.md) {
                            field("私网 IPv4 监听地址") {
                                HStack {
                                    TextField("私网 IPv4 监听地址", text: $bindIP, prompt: Text("服务器上的私网 IP"))
                                        .accessibilityLabel("私网 IPv4 监听地址")
                                    if privateAddresses.count > 1 {
                                        Menu("选择地址") {
                                            ForEach(privateAddresses, id: \.self) { ip in
                                                Button(ip) {
                                                    if node.host.isEmpty || node.host == bindIP { node.host = ip }
                                                    bindIP = ip
                                                }
                                            }
                                        }
                                    }
                                }
                            }
                            if database { textField("端口", text: $node.port, prompt: defaultPort).frame(width: 104) }
                        }
                    }
                    if !database {
                        HStack(alignment: .top, spacing: AppSpacing.md) {
                            textField("应用访问主机名或 IP", text: $node.host, prompt: "应用容器可访问的地址")
                            textField("端口", text: $node.port, prompt: defaultPort).frame(width: 104)
                        }
                    }
                    if dockerNode, let dockerSource {
                        let endpoints = dockerSource.candidate["endpoints"].array
                        if endpoints.count > 1 {
                            Menu("选择容器发布地址") {
                                ForEach(endpoints, id: \.dockerEndpoint) { endpoint in
                                    Button(endpoint.dockerEndpoint) {
                                        node.host = endpoint["host"].string
                                        node.port = endpoint["port"].string
                                    }
                                }
                            }
                        } else if endpoints.isEmpty {
                            Text("请填写应用能访问的主机名或 IP 和端口。")
                                .font(AppTypography.caption)
                                .foregroundStyle(DeployStyle.muted)
                        }
                    }
                    if registered && nodes.count > 1 && !dockerNode {
                        Button("移除此节点") { nodes.removeAll { $0.id == node.id } }
                        Divider()
                    }
                }
                if registered && kind == "kafka" && nodes.count < 32 {
                    Button("添加 Broker 地址") { nodes.append(BaseServiceNodeDraft()) }
                }
                if inspectingDocker {
                    ProgressView("正在检测 Docker 与私网地址…").controlSize(.small)
                } else if !dockerError.isEmpty {
                    Text(dockerError).font(AppTypography.caption).foregroundStyle(DeployStyle.muted)
                } else if !dockerState["detail"].string.isEmpty {
                    Text(dockerState["detail"].string).font(AppTypography.caption).foregroundStyle(DeployStyle.muted)
                }
                if !registered {
                    Toggle("缺少组件时安装 Docker，授权当前 SSH 用户访问 Docker", isOn: $installDocker)
                        .toggleStyle(.checkbox)
                }
            }
        }
    }

    private var registrationFields: some View {
        GroupBox("服务信息") {
            VStack(alignment: .leading, spacing: AppSpacing.sm) {
                textField("服务版本（可选）", text: $version)
                if kind == "kafka" || kind == "redis" || kind == "zookeeper" {
                    field("CA 证书 PEM（可选）") {
                        TextField("CA 证书 PEM（可选）", text: $caPEM, prompt: Text(""), axis: .vertical)
                            .lineLimit(2...5)
                            .accessibilityLabel("CA 证书 PEM（可选）")
                    }
                }
            }
        }
    }

    private var deploymentFields: some View {
        GroupBox(database ? "数据库与凭据" : "存储与依赖") {
            VStack(alignment: .leading, spacing: AppSpacing.sm) {
                if database {
                    HStack(alignment: .top, spacing: AppSpacing.md) {
                        textField("数据库名称", text: $databaseName)
                        textField("应用账号", text: $appUsername)
                    }
                    HStack(alignment: .top, spacing: AppSpacing.md) {
                        field("管理员密码") {
                            AppCredentialField("管理员密码", text: $adminPassword, prompt: Text("16–256 字节"))
                                .accessibilityLabel("管理员密码")
                        }
                        field("应用密码") {
                            AppCredentialField("应用密码", text: $appPassword, prompt: Text("16–256 字节"))
                                .accessibilityLabel("应用密码")
                        }
                    }
                } else {
                    textField("数据目录", text: $dataDirectory, prompt: "留空使用 Docker 卷")
                }
                if kind == "nacos" {
                    let databases = model.databases.filter { $0.deploymentEnvironment == environment && $0["driver"].string == "postgres" }
                    field("Nacos 专用 PostgreSQL") {
                        Picker("Nacos 专用 PostgreSQL", selection: $databaseID) {
                            Text(databases.isEmpty ? "此环境暂无 PostgreSQL 连接" : "选择数据库连接").tag("")
                            ForEach(databases) { Text($0["name"].string).tag($0.id) }
                        }
                        .disabled(databases.isEmpty)
                    }
                }
            }
        }
    }

    private func field<Control: View>(_ label: String, @ViewBuilder _ control: () -> Control) -> some View {
        VStack(alignment: .leading, spacing: AppSpacing.xxs) {
            Text(label).font(AppTypography.label).accessibilityHidden(true)
            control().labelsHidden().textFieldStyle(.roundedBorder)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var defaultPort: String {
        if kind == "zookeeper" { return "2181" }
        if kind == "postgres" { return "5432" }
        return template.map { String($0.port) } ?? ""
    }

    private func textField(_ label: String, text: Binding<String>, prompt: String = "") -> some View {
        field(label) {
            TextField(label, text: text, prompt: Text(prompt)).accessibilityLabel(label)
        }
    }

    private func loadTemplates() async {
        templateError = nil
        do {
            let values = try await NativeBridge.call("ListBaseServiceTemplates").array.map(BaseServiceTemplate.init)
            guard !Task.isCancelled else { return }
            templates = values.filter { !registered || !BaseServiceLabel.isDatabase($0.id) }
            if templates.isEmpty {
                templateError = "暂无可用模板"
            } else if template == nil, let first = templates.first, existing == nil {
                kind = first.id
            }
        } catch {
            if !Task.isCancelled { templateError = error.localizedDescription }
        }
    }

    private func inspectTargetServer(_ id: String) async {
        guard existing == nil, !registered else { return }
        dockerState = J(nil)
        dockerError = ""
        bindIP = ""
        nodes[0].host = ""
        installDocker = false
        inspectingDocker = !id.isEmpty
        guard !id.isEmpty else { return }
        do {
            let result = try await NativeBridge.call("InspectServerDocker", [id])
            guard !Task.isCancelled, targetServerID == id else { return }
            dockerState = result
            if bindIP.isEmpty, let ip = privateAddresses.first { bindIP = ip }
            if nodes[0].host.isEmpty { nodes[0].host = bindIP }
        } catch {
            guard !Task.isCancelled, targetServerID == id else { return }
            dockerError = error.localizedDescription
        }
        inspectingDocker = false
    }

    private func save() async {
        guard canSave else { return }
        working = true
        saveError = nil
        defer { working = false }
        let instance: J
        do {
            instance = try await saveConfiguration()
            guard !instance.id.isEmpty else { throw BridgeError(message: "后台未返回已保存的基础服务记录，请重试") }
        } catch {
            saveError = error.localizedDescription
            return
        }
        if dockerSource != nil { model.applySavedBaseService(instance) }
        var job: J?
        if existing == nil && !registered && !saveDraft {
            let input: [String: Any] = ["instanceId": instance.id, "action": "deploy", "installDocker": installDocker]
            job = await model.perform("RunBaseServiceOperation", [input], refreshAfter: false)
        }
        done(instance, job)
        dismiss()
    }

    private func saveConfiguration() async throws -> J {
        if database && existing == nil {
            let input: [String: Any] = [
                "name": name, "environment": environment, "serverId": nodes[0].serverID, "driver": kind,
                "engineVersion": template?.version ?? "", "listenIp": bindIP,
                "port": Int(nodes[0].port) ?? template?.port ?? 0, "databaseName": databaseName,
                "appUsername": appUsername, "password": adminPassword, "appPassword": appPassword
            ]
            return try await NativeBridge.call("CreateManagedDatabase", [input])
        }
        let input: [String: Any] = [
            "name": name, "kind": kind, "environment": environment, "management": registered ? "registered" : "managed",
            "version": registered ? version : template?.version ?? "", "nodes": nodes.map(\.value),
            "bindIp": bindIP, "dataDirectory": dataDirectory, "databaseId": kind == "nacos" ? databaseID : "", "caPem": caPEM
        ]
        if let dockerSource {
            return try await NativeBridge.call("RegisterDockerBaseService", [dockerSource.serverID, dockerSource.id, input])
        }
        let args: [Any] = existing.map { [$0.id, input] } ?? [input]
        return try await NativeBridge.call(existing == nil ? "CreateBaseService" : "UpdateBaseService", args)
    }
}

private extension J {
    var dockerEndpoint: String { BaseServiceLabel.endpoint(self) }
}

private struct BaseServiceAccountEditor: View {
    @Environment(\.dismiss) private var dismiss
    let service: J
    let done: () -> Void
    @State private var username = ""
    @State private var password = ""
    @State private var topic = ""
    @State private var group = ""
    @State private var namespace = ""
    @State private var keyPrefix = ""
    @State private var read = true
    @State private var write = false
    @State private var saving = false
    @State private var zooKeeperDigest = false
    @State private var saveError: String?

    private var kind: String { service["kind"].string }
    private var managed: Bool { service["management"].string == "managed" }
    private var anonymous: Bool { kind == "zookeeper" && !zooKeeperDigest }
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            SectionHeading("添加应用账号", service["name"].string).padding(.horizontal, 18).padding(.top, 18)
            Form {
                if kind == "zookeeper" {
                    Toggle("使用 Digest 认证", isOn: $zooKeeperDigest)
                }
                if !anonymous {
                    TextField("账号", text: $username)
                    AppCredentialField(managed ? "密码（留空自动生成）" : "现有密码", text: $password)
                }
                if kind == "kafka" {
                    TextField("Topic（逗号分隔）", text: $topic)
                    if read { TextField("消费组（逗号分隔，支持前缀 *）", text: $group) }
                } else if kind == "redis" && managed {
                    TextField("键前缀", text: $keyPrefix)
                } else if kind == "nacos" {
                    TextField("Namespace ID", text: $namespace)
                }
                if kind == "kafka" || kind == "redis" && managed {
                    Toggle("读取", isOn: $read)
                    Toggle("写入", isOn: $write)
                }
                if managed { Text("保存后通过「应用配置」将账号应用到服务。").foregroundStyle(DeployStyle.muted) }
            }
            .formStyle(.grouped)
            if let saveError {
                Text(saveError).font(AppTypography.body).foregroundStyle(AppColors.danger)
                    .padding(.horizontal, 18)
                    .textSelection(.enabled)
            }
            HStack {
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("保存") { Task { await save() } }
                    .buttonStyle(DeployPrimaryButtonStyle())
                    .keyboardShortcut(.defaultAction)
                    .disabled(saving || (!anonymous && (username.isEmpty || (!managed && password.isEmpty))))
            }
            .padding(18)
        }
        .frame(width: 500, height: 350)
        .background(DeployStyle.canvas)
        .environment(\.colorScheme, .light)
    }

    private func save() async {
        saving = true
        saveError = nil
        defer { saving = false }
        let input: [String: Any] = [
            "instanceId": service.id, "username": anonymous ? "anonymous" : username, "password": anonymous ? "" : password,
            "access": ["anonymous": anonymous, "topic": topic, "group": group, "namespace": namespace,
                       "keyPrefix": keyPrefix, "read": read, "write": write]
        ]
        do {
            _ = try await NativeBridge.call("AddBaseServiceAccount", [input])
            done()
            dismiss()
        } catch {
            saveError = error.localizedDescription
        }
    }
}

#if DEBUG
struct BaseServicesPage_Previews: PreviewProvider {
    static var previews: some View {
        BaseServicesPage().environmentObject(AppModel())
            .frame(width: 1000, height: 650)
    }
}

struct DockerBaseServiceRegistration_Previews: PreviewProvider {
    static var previews: some View {
        let model = AppModel()
        model.servers = [J(["id": "preview", "name": "示例开发服务器"])]
        let candidate = J([
            "id": "preview-container", "name": "redis-cache", "kind": "redis",
            "version": "8.2", "image": "redis:8.2",
            "endpoints": [["host": "10.0.0.16", "port": 6379]]
        ])
        return BaseServiceEditor(
            existing: nil, registered: true, defaultEnvironment: "",
            dockerSource: DockerBaseServiceSelection(serverID: "preview", candidate: candidate)
        ) { _, _ in }
        .environmentObject(model)
    }
}
#endif
