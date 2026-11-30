import SwiftUI

struct DeploymentServiceBindingsPanel: View {
    @EnvironmentObject private var model: AppModel
    let deployment: J
    @State private var bindings: [J] = []
    @State private var adding = false
    @State private var editing: J?
    @State private var removing: J?

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                SectionHeading("关联服务", deployment.deploymentEnvironmentLabel)
                Spacer()
                Button("添加绑定") { adding = true }
                    .buttonStyle(DeploySecondaryButtonStyle())
            }
            if bindings.isEmpty {
                Text("选择与部署环境相同的服务实例及应用账号。")
                    .foregroundStyle(DeployStyle.muted)
            }
            ForEach(bindings) { binding in
                HStack {
                    let instance = model.baseServices.first { $0.id == binding["instanceId"].string }
                    VStack(alignment: .leading, spacing: 3) {
                        if let instance {
                            Button(instance["name"].string) { model.openBaseService(instance.id) }
                                .buttonStyle(.link)
                        } else {
                            Text("服务实例")
                        }
                        Text(binding["prefix"].string).font(.caption).foregroundStyle(DeployStyle.muted)
                    }
                    Spacer()
                    Button("编辑") { editing = binding }
                    Button("移除", role: .destructive) { removing = binding }
                }
            }
        }
        .padding(18)
        .frame(maxWidth: .infinity, alignment: .leading)
        .deployCard(fill: DeployStyle.overviewPanel)
        .task(id: deployment.id) {
            await model.loadBaseServices()
            await reload()
        }
        .sheet(isPresented: $adding) {
            DeploymentServiceBindingEditor(deployment: deployment, binding: nil) { bindings = $0 }
        }
        .sheet(item: $editing) { binding in
            DeploymentServiceBindingEditor(deployment: deployment, binding: binding) { bindings = $0 }
        }
        .confirmationDialog("移除此应用的服务绑定？", isPresented: Binding(
            get: { removing != nil }, set: { if !$0 { removing = nil } }
        )) {
            Button("移除绑定", role: .destructive) {
                guard let binding = removing else { return }
                Task {
                    if let result = await model.perform("DeleteDeploymentServiceBinding", [deployment.id, binding.id], refreshAfter: false) {
                        bindings = result.array
                    }
                    removing = nil
                }
            }
        }
    }

    private func reload() async {
        bindings = await model.perform("ListDeploymentServiceBindings", [deployment.id], refreshAfter: false)?.array ?? []
    }
}

private struct DeploymentServiceBindingEditor: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    let deployment: J
    let binding: J?
    let onSaved: ([J]) -> Void
    @State private var instanceID: String
    @State private var accountID: String
    @State private var prefix: String
    @State private var mappings: [String: String]
    @State private var accounts: [J] = []
    @State private var saving = false
    @State private var showMapping = false

    init(deployment: J, binding: J?, onSaved: @escaping ([J]) -> Void) {
        self.deployment = deployment
        self.binding = binding
        self.onSaved = onSaved
        _instanceID = State(initialValue: binding?["instanceId"].string ?? "")
        _accountID = State(initialValue: binding?["accountId"].string ?? "")
        _prefix = State(initialValue: binding?["prefix"].string ?? "")
        _mappings = State(initialValue: binding?["mapping"].object as? [String: String] ?? [:])
    }

    private var candidates: [J] {
        model.baseServices.filter { $0.deploymentEnvironment == deployment.deploymentEnvironment && !BaseServiceLabel.isDatabase($0["kind"].string) }
    }
    private var kind: String { candidates.first { $0.id == instanceID }?["kind"].string ?? "" }
    private var fields: [String] {
        switch kind {
        case "redis": ["HOST", "PORT", "USERNAME", "PASSWORD"]
        case "kafka": ["BOOTSTRAP_SERVERS", "SECURITY_PROTOCOL", "SASL_MECHANISM", "USERNAME", "PASSWORD", "CA_PEM_BASE64", "SASL_JAAS_CONFIG", "TOPIC", "GROUP_ID"]
        case "nacos": ["SERVER_ADDR", "NAMESPACE", "USERNAME", "PASSWORD"]
        case "zookeeper": ["CONNECT_STRING", "USERNAME", "PASSWORD", "CA_PEM_BASE64"]
        default: []
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            SectionHeading("绑定基础服务", deployment.deploymentEnvironmentLabel)
                .padding(.horizontal, 18).padding(.top, 18)
            Form {
                Picker("实例", selection: $instanceID) {
                    Text("请选择").tag("")
                    ForEach(candidates) { item in
                        Text(item["name"].string + " · " + BaseServiceLabel.name(item["kind"].string)).tag(item.id)
                    }
                }
                Picker("应用账号", selection: $accountID) {
                    Text("请选择").tag("")
                    ForEach(accounts) { account in Text(BaseServiceLabel.accountName(account)).tag(account.id) }
                }
                if instanceID.isEmpty && candidates.isEmpty {
                    Text("请先在「基础服务」登记或部署同环境的实例。").foregroundStyle(DeployStyle.muted)
                } else if !instanceID.isEmpty && accounts.isEmpty {
                    Text("请先为所选服务添加应用账号。").foregroundStyle(DeployStyle.muted)
                }
                TextField("变量前缀", text: $prefix, prompt: Text(kind.uppercased()))
                DisclosureGroup("自定义变量映射", isExpanded: $showMapping) {
                    ForEach(fields, id: \.self) { field in
                        let suggested = (prefix.isEmpty ? kind.uppercased() : prefix.uppercased()) + "_" + field
                        TextField(field, text: Binding(
                            get: { mappings[field] ?? "" }, set: { mappings[field] = $0 }
                        ), prompt: Text(suggested))
                    }
                }
                if deployment["workloadKind"].string == "compose" && deployment["composeRuntimePath"].string.isEmpty {
                    Text("请先在部署配置中设置此环境的 Compose 运行文件。").foregroundStyle(DeployStyle.muted)
                }
            }
            .formStyle(.grouped)
            HStack {
                Spacer()
                Button("取消") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("保存") { Task { await save() } }
                    .buttonStyle(DeployPrimaryButtonStyle())
                    .keyboardShortcut(.defaultAction)
                    .disabled(saving || instanceID.isEmpty || accountID.isEmpty ||
                              (deployment["workloadKind"].string == "compose" && deployment["composeRuntimePath"].string.isEmpty))
            }
            .padding(18)
        }
        .frame(width: 550, height: 455)
        .background(DeployStyle.canvas)
        .task(id: instanceID) {
            let id = instanceID
            guard !id.isEmpty else { accounts = []; return }
            let values = await model.perform("GetBaseService", [id], refreshAfter: false)?["accounts"].array ?? []
            guard instanceID == id else { return }
            accounts = values
            if !accounts.contains(where: { $0.id == accountID }) { accountID = "" }
        }
        .onChange(of: instanceID) { _ in mappings = [:] }
    }

    private func save() async {
        saving = true
        defer { saving = false }
        let input: [String: Any] = [
            "id": binding?.id ?? "", "instanceId": instanceID, "accountId": accountID,
            "prefix": prefix, "mapping": mappings.filter { !$0.value.isEmpty }
        ]
        if let result = await model.perform("SetDeploymentServiceBinding", [deployment.id, input], refreshAfter: false) {
            onSaved(result.array)
            dismiss()
        }
    }
}

struct ServerBaseServicesPanel: View {
    @EnvironmentObject private var model: AppModel
    let server: J
    let inventory: J
    let loadingInventory: Bool
    let refreshContainers: () -> Void
    @State private var docker = J(nil)
    @State private var job = J(nil)
    @State private var confirming = false
    @State private var checking = false
    @State private var importing: DockerBaseServiceSelection?
    @State private var registeredContainers: [String: String] = [:]
    @State private var lastRegistration: J?

    private var related: [J] {
        model.baseServices.filter { service in service["nodes"].array.contains { $0["serverId"].string == server.id } }
    }

    private var candidates: [J] {
        guard inventory["serverId"].string == server.id, !inventory["stale"].bool else { return [] }
        let registeredIDs = Set(model.baseServices.map(\.id))
        return inventory["baseServiceCandidates"].array.filter { candidate in
            let registered = registeredContainers[candidate.id] ?? candidate["serviceId"].string
            return !registeredIDs.contains(registered)
        }
    }

    var body: some View {
        GroupBox("Docker 与基础服务") {
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    Text(docker["detail"].string.isEmpty ? "检查 Docker Engine 和 Compose" : docker["detail"].string)
                    Spacer()
                    Button("检测") { Task { await detect() } }.disabled(checking)
                    if docker["canInstall"].bool {
                        Button("安装 Docker") { confirming = true }
                            .disabled(!job.isNull && !["succeeded", "failed", "canceled"].contains(job["status"].string))
                    }
                }
                if checking { ProgressView().controlSize(.small).accessibilityLabel("正在检测 Docker") }
                if !docker["version"].string.isEmpty {
                    Text("Docker " + docker["version"].string + " · " + docker["architecture"].string).foregroundStyle(DeployStyle.muted)
                }
                if !job.isNull {
                    HStack {
                        StateBadge(state: job["status"].string)
                        Text(job["error"].string.isEmpty ? job["message"].string : job["error"].string)
                    }
                }
                Divider()
                HStack {
                    Text("本机基础服务").font(AppTypography.headline)
                    Spacer()
                    Menu("从容器添加") {
                        ForEach(candidates) { candidate in
                            Button("\(candidate["name"].string) · \(BaseServiceLabel.name(candidate["kind"].string))") {
                                importing = DockerBaseServiceSelection(serverID: server.id, candidate: candidate)
                            }
                        }
                        if candidates.isEmpty {
                            Text(inventory.isNull || inventory["stale"].bool
                                 ? "请先刷新服务器容器清单"
                                 : inventory["baseServiceDiscoveryError"].string.isEmpty
                                    ? "暂无可登记的基础服务容器"
                                    : "读取基础服务失败")
                        }
                        Button("刷新容器", action: refreshContainers)
                    }
                    .disabled(loadingInventory)
                    .help("选择此服务器上正在运行的基础服务容器")
                    Button("管理基础服务") { model.section = .baseServices }
                        .buttonStyle(.link)
                }
                if let lastRegistration {
                    let pending = lastRegistration["sharedSyncPending"].bool && !model.sharedUpToDate
                    Label(pending ? "已登记到本机，等待共享工作区同步" : "已登记", systemImage: "checkmark.circle")
                        .font(AppTypography.body)
                        .foregroundStyle(DeployStyle.green)
                }
                if related.isEmpty {
                    Text("此服务器暂无已登记或部署的服务。可从容器添加已有服务。")
                        .font(AppTypography.body)
                        .foregroundStyle(DeployStyle.muted)
                }
                ForEach(related) { service in
                    serviceRow(service)
                }
            }
            .padding(6)
        }
        .task(id: model.manualRefreshRevision) { await model.loadBaseServices() }
        .sheet(item: $importing) { selection in
            BaseServiceEditor(existing: nil, registered: true, defaultEnvironment: "", dockerSource: selection) { instance, _ in
                registeredContainers[selection.id] = instance.id
                lastRegistration = instance
            }
        }
        .task(id: job.id) {
            let id = job.id
            guard !id.isEmpty else { return }
            while !Task.isCancelled {
                guard let state = try? await NativeBridge.call("GetJob", [id]) else { return }
                job = state
                if ["succeeded", "failed", "canceled"].contains(state["status"].string) {
                    await detect()
                    return
                }
                try? await Task.sleep(nanoseconds: 1_500_000_000)
            }
        }
        .confirmationDialog("安装服务器 Docker 组件？", isPresented: $confirming) {
            Button("安装 Docker") {
                Task { job = await model.perform("InstallServerDocker", [server.id], refreshAfter: false) ?? J(nil) }
            }
        } message: {
            Text("通过官方软件仓库安装所需组件。首次安装将授权当前 SSH 用户访问 Docker。")
        }
    }

    private func serviceRow(_ service: J) -> some View {
        let kind = service["kind"].string
        let source = service["management"].string == "managed" ? "自部署" : "登记"
        let nodes = service["nodes"].array.filter { $0["serverId"].string == server.id }
        let detail = [BaseServiceLabel.name(kind), service.deploymentEnvironmentLabel, source].joined(separator: " · ")
        return VStack(alignment: .leading, spacing: AppSpacing.xxs) {
            HStack(alignment: .firstTextBaseline) {
                Button(service["name"].string) { model.openBaseService(service.id) }
                    .buttonStyle(.link)
                    .font(AppTypography.headline)
                Spacer(minLength: AppSpacing.xs)
                StateBadge(state: BaseServiceLabel.state(service["status"].string))
            }
            Text(detail).font(AppTypography.caption).foregroundStyle(DeployStyle.muted)
            Text(nodes.map(BaseServiceLabel.endpoint).joined(separator: " · "))
                .font(AppTypography.monospaced)
                .textSelection(.enabled)
            Text(bindingDetail(service, kind: kind))
                .font(AppTypography.caption)
                .foregroundStyle(DeployStyle.muted)
        }
        .padding(AppSpacing.sm)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(DeployStyle.canvas, in: RoundedRectangle(cornerRadius: AppRadius.small))
    }

    private func bindingDetail(_ service: J, kind: String) -> String {
        if BaseServiceLabel.isDatabase(kind) { return "通过部署配置中的「数据库」关联" }
        let count = service["accountCount"].int
        return count == 0 ? "待添加应用账号" : "\(count) 个应用账号，可在同环境的「关联服务」中选择"
    }

    private func detect() async {
        checking = true
        defer { checking = false }
        docker = await model.perform("InspectServerDocker", [server.id], refreshAfter: false) ?? J(nil)
    }
}
