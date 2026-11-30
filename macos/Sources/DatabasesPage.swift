import SwiftUI

private struct DatabaseFormRequest: Identifiable {
    let id = UUID()
    let connection: J?
    var instance: J? = nil
}

private struct CreateRemoteDatabaseSheet: View {
    @Environment(\.dismiss) private var dismiss
    let connection: J
    let onCreated: (String) -> Void
    @State private var name = ""
    @State private var creating = false
    @State private var errorMessage = ""

    private var trimmedName: String { name.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var validName: Bool {
        trimmedName.range(of: "^[A-Za-z][A-Za-z0-9_]{0,62}$", options: .regularExpression) != nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            SectionHeading("创建 Database", "目标连接：\(connection["name"].string) · \(connection["host"].string)")
                .padding(24)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(DeployStyle.overviewHeader)
            Rectangle().fill(DeployStyle.line).frame(height: 1)
            VStack(alignment: .leading, spacing: 12) {
                Text("数据库名称")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(DeployStyle.ink)
                TextField("例如 app_data", text: $name)
                    .textFieldStyle(.roundedBorder)
                    .disabled(creating)
                Text("以字母开头，仅使用字母、数字和下划线，最多 63 个字符。此操作会在远程数据库服务器上创建新库。")
                    .font(.system(size: 11))
                    .foregroundStyle(DeployStyle.muted)
                if !errorMessage.isEmpty {
                    Text(errorMessage).foregroundStyle(.red).textSelection(.enabled)
                }
            }
            .padding(24)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(DeployStyle.canvas)
            Rectangle().fill(DeployStyle.line).frame(height: 1)
            HStack(spacing: 12) {
                Spacer()
                Button("取消") { dismiss() }
                    .buttonStyle(DeploySecondaryButtonStyle(height: 34))
                    .disabled(creating)
                Button(creating ? "正在创建…" : "创建 Database") {
                    guard validName else {
                        errorMessage = "请输入符合规则的数据库名称。"
                        return
                    }
                    creating = true
                    errorMessage = ""
                    Task {
                        defer { creating = false }
                        do {
                            _ = try await NativeBridge.call("CreateRemoteDatabase", [connection.id, trimmedName], timeoutSeconds: 25)
                            onCreated(trimmedName)
                            dismiss()
                        } catch {
                            errorMessage = error.localizedDescription
                        }
                    }
                }
                .buttonStyle(DeployPrimaryButtonStyle())
                .disabled(creating)
            }
            .padding(16)
            .background(DeployStyle.overviewPanel)
        }
        .frame(width: 480)
        .environment(\.colorScheme, .light)
    }
}

struct DatabasesPage: View {
    @EnvironmentObject private var model: AppModel
    @State private var selectedID: String?
    @State private var environmentFilter = ""
    @State private var showingInstances = false
    @State private var pendingConnectionInstance: J?
    @State private var schema = ""
    @State private var schemas: [J] = []
    @State private var tables: [J] = []
    @State private var selectedTable = ""
    @State private var columns: [J] = []
    @State private var indexes: [J] = []
    @State private var page = J(nil)
    @State private var pageNumber = 1
    @State private var sortColumn = ""
    @State private var sortDesc = false
    @State private var tab = 0
    @State private var formRequest: DatabaseFormRequest?
    @State private var createDatabaseConnection: J?
    @State private var deleteTarget: J?
    @State private var browserMessage = ""
    @State private var connectionMessage = ""
    @State private var testingConnection = false
    @State private var loadingSchemas = false
    @State private var loadingTables = false

    private var visibleConnections: [J] {
        model.databases.filter { environmentFilter.isEmpty || $0.deploymentEnvironment == environmentFilter }
    }

    private var selected: J? { visibleConnections.first { $0.id == selectedID } }

    var body: some View {
        HStack(spacing: 0) {
            VStack(spacing: 0) {
                HStack {
                    WorkspaceListHeader(title: "数据库", count: visibleConnections.count)
                    Spacer()
                    Button { showingInstances = true } label: { Image(systemName: "server.rack") }
                        .buttonStyle(DeploySecondaryButtonStyle())
                        .help("管理数据库实例")
                        .accessibilityLabel("管理数据库实例")
                    Button { formRequest = DatabaseFormRequest(connection: nil) } label: { Image(systemName: "plus") }
                        .buttonStyle(DeploySecondaryButtonStyle())
                        .help("添加数据库")
                }
                .padding(14)
                .background(DeployStyle.overviewHeader)
                Rectangle().fill(DeployStyle.line).frame(height: 1)
                HStack(spacing: AppSpacing.xs) {
                    Text("数据库环境")
                        .font(AppTypography.label)
                        .foregroundStyle(DeployStyle.muted)
                        .accessibilityHidden(true)
                    Spacer()
                    Picker("数据库环境", selection: $environmentFilter) {
                        Text("全部").tag("")
                        ForEach(DeploymentEnvironmentLabel.values, id: \.self) { value in
                            Text(DeploymentEnvironmentLabel.name(value)).tag(value)
                        }
                    }
                    .pickerStyle(.menu)
                    .labelsHidden()
                    .controlSize(.small)
                    .accessibilityLabel("数据库环境")
                }
                .padding(.horizontal, AppSpacing.rowInset)
                .padding(.vertical, AppSpacing.xs)
                .background(DeployStyle.panel, in: RoundedRectangle(cornerRadius: AppRadius.small))
                .padding(.horizontal, 10)
                .padding(.top, AppSpacing.xs)
                .onChange(of: environmentFilter) { _ in
                    if selected == nil { selectedID = nil }
                }
                ScrollView(.vertical, showsIndicators: false) {
                    LazyVStack(spacing: 5) {
                        ForEach(visibleConnections, id: \.id) { connection in
                            let isSelected = selectedID == connection.id
                            Button {
                                selectedID = connection.id
                            } label: {
                                HStack(spacing: 11) {
                                    Image(systemName: "externaldrive")
                                        .font(.system(size: 15, weight: .medium))
                                        .foregroundStyle(DeployStyle.green)
                                        .frame(width: 30, height: 30)
                                        .background(DeployStyle.greenSoft, in: RoundedRectangle(cornerRadius: 8))
                                    VStack(alignment: .leading, spacing: 5) {
                                        Text(connection["name"].string)
                                            .font(.system(size: 12, weight: .semibold))
                                            .foregroundStyle(DeployStyle.ink)
                                            .lineLimit(1)
                                        Text("\(connection.deploymentEnvironmentLabel) · \(databaseSourceLabel(connection["source"].string)) · \(connection["host"].string):\(connection["port"].string)")
                                            .font(.system(size: 10, design: .monospaced))
                                            .foregroundStyle(DeployStyle.muted)
                                            .lineLimit(1)
                                    }
                                    Spacer(minLength: 0)
                                    if isSelected {
                                        Capsule().fill(DeployStyle.greenBright).frame(width: 3, height: 20)
                                    }
                                }
                                .padding(.horizontal, 12)
                                .frame(maxWidth: .infinity, minHeight: 56, alignment: .leading)
                                .background(isSelected ? DeployStyle.greenSoft : Color.clear,
                                            in: RoundedRectangle(cornerRadius: 10))
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                            .accessibilityAddTraits(isSelected ? .isSelected : [])
                        }
                    }
                    .padding(10)
                }
                .background(DeployStyle.canvas)
            }
            .frame(minWidth: 240, idealWidth: 280, maxWidth: 330)
            .background(DeployStyle.canvas)
            Rectangle().fill(DeployStyle.line).frame(width: 1)
            if let connection = selected {
                PageContainer {
                    HStack {
                        SectionHeading(connection["name"].string,
                                       connection["databaseName"].string.isEmpty
                                           ? connection["driver"].string.uppercased()
                                           : "\(connection["driver"].string.uppercased()) · \(connection["databaseName"].string)")
                        Spacer()
                    }
                    HStack(spacing: 10) {
                        Button(testingConnection ? "正在测试…" : "测试连接") { testConnection(connection.id) }
                            .buttonStyle(DeploySecondaryButtonStyle())
                            .disabled(testingConnection)
                        Button("编辑连接") { formRequest = DatabaseFormRequest(connection: connection) }
                            .buttonStyle(DeploySecondaryButtonStyle())
                        Spacer()
                        Button("移除", role: .destructive) { deleteTarget = connection }
                            .buttonStyle(DeploySecondaryButtonStyle())
                    }
                    HStack(spacing: 12) {
                        InfoTile(title: "驱动", value: connection["driver"].string.uppercased(), symbol: "externaldrive")
                        InfoTile(title: "数据库", value: connection["databaseName"].string.isEmpty ? "未指定" : connection["databaseName"].string, symbol: "cylinder.split.1x2")
                        InfoTile(title: "数据表", value: schema.isEmpty ? "—" : "\(tables.count)", symbol: "tablecells")
                    }
                    VStack(alignment: .leading, spacing: 14) {
                        SectionHeading("连接信息", "远程数据库与只读访问账号")
                        HStack(spacing: 24) {
                            databaseDetail("环境", connection.deploymentEnvironmentLabel)
                            databaseDetail("来源", databaseSourceLabel(connection["source"].string))
                            if !connection["managedInstanceId"].string.isEmpty {
                                Button("打开自部署实例") { model.openBaseService(connection["managedInstanceId"].string) }
                                    .buttonStyle(.link)
                            }
                            databaseDetail("主机地址", "\(connection["host"].string):\(connection["port"].string)")
                            databaseDetail("登录用户", connection["username"].string)
                            databaseDetail("TLS", connection["sslMode"].string == "disable" ? "未启用" : "已启用")
                        }
                        if !connection["lastError"].string.isEmpty {
                            Text(connection["lastError"].string)
                                .font(.system(size: 11))
                                .foregroundStyle(.orange)
                                .textSelection(.enabled)
                        }
                    }
                    .padding(18)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .deployCard(fill: DeployStyle.overviewPanel)
                    databaseBrowser(connection)
                }
                .task(id: connection.id) { loadSchemas(connection.id) }
                .overlay(alignment: .bottomTrailing) {
                    if !connectionMessage.isEmpty {
                        HStack(alignment: .top, spacing: 10) {
                            Image(systemName: testingConnection ? "arrow.triangle.2.circlepath" :
                                  connectionMessage == "数据库连接成功。" ? "checkmark.circle.fill" : "exclamationmark.circle.fill")
                                .foregroundStyle(connectionMessage == "数据库连接成功。" ? DeployStyle.green : .orange)
                            Text(connectionMessage)
                                .font(.system(size: 12))
                                .foregroundStyle(DeployStyle.ink)
                                .lineLimit(3)
                                .textSelection(.enabled)
                                .help(connectionMessage)
                            Button { connectionMessage = "" } label: {
                                Image(systemName: "xmark")
                                    .font(.system(size: 10, weight: .semibold))
                            }
                            .buttonStyle(.plain)
                            .foregroundStyle(DeployStyle.muted)
                            .help("关闭提示")
                        }
                        .padding(14)
                        .frame(maxWidth: 410, alignment: .leading)
                        .deployCard(fill: DeployStyle.overviewPanel)
                        .padding(24)
                        .transition(.move(edge: .bottom).combined(with: .opacity))
                        .accessibilityElement(children: .contain)
                    }
                }
                .animation(.easeOut(duration: 0.2), value: connectionMessage.isEmpty)
            } else {
                VStack(spacing: 12) {
                    Image(systemName: "externaldrive")
                        .font(.system(size: 28, weight: .light))
                        .foregroundStyle(DeployStyle.green)
                        .frame(width: 68, height: 68)
                        .background(DeployStyle.greenSoft, in: RoundedRectangle(cornerRadius: 19))
                    Text("选择数据库连接")
                        .font(.system(size: 16, weight: .semibold))
                        .foregroundStyle(DeployStyle.ink)
                    Text("查看连接信息、数据表和只读数据。")
                        .font(.system(size: 12))
                        .foregroundStyle(DeployStyle.muted)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .background(DeployStyle.canvas)
            }
        }
        .environment(\.colorScheme, .light)
        .sheet(isPresented: $showingInstances, onDismiss: {
            if let instance = pendingConnectionInstance {
                formRequest = DatabaseFormRequest(connection: nil, instance: instance)
                pendingConnectionInstance = nil
            }
        }) {
            ManagedDatabasesView { instance in
                pendingConnectionInstance = instance
                showingInstances = false
            }
            .environmentObject(model)
        }
        .sheet(item: $formRequest) { request in
            DatabaseFormView(connection: request.connection, instance: request.instance) { saved in
                model.applySavedDatabaseConnection(saved)
                if formRequest?.id == request.id {
                    formRequest = nil
                }
            }
            .id(request.id)
        }
        .sheet(item: $createDatabaseConnection) { connection in
            CreateRemoteDatabaseSheet(connection: connection) { name in
                loadSchemas(connection.id, selecting: name)
            }
        }
        .onChange(of: selectedID) { _ in
            schema = ""
            schemas = []
            tables = []
            selectedTable = ""
            columns = []
            indexes = []
            page = J(nil)
            browserMessage = ""
            connectionMessage = ""
            loadingSchemas = false
            loadingTables = false
        }
        .confirmationDialog("移除数据库连接？", isPresented: Binding(
            get: { deleteTarget != nil },
            set: { if !$0 { deleteTarget = nil } }
        )) {
            Button("移除", role: .destructive) {
                guard let target = deleteTarget else { return }
                Task {
                    await model.perform("DeleteDatabaseConnection", [target.id])
                    selectedID = nil
                    deleteTarget = nil
                }
            }
        }
    }

    private func databaseDetail(_ title: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(title)
                .font(.system(size: 11))
                .foregroundStyle(DeployStyle.muted)
            Text(value.isEmpty ? "—" : value)
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(DeployStyle.ink)
                .lineLimit(1)
                .textSelection(.enabled)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func databaseBrowser(_ connection: J) -> some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack {
                SectionHeading("浏览数据", "选择 Schema 和数据表，以只读方式查看内容")
                Spacer()
                Label("数据浏览只读", systemImage: "eye")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(DeployStyle.green)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 6)
                    .background(DeployStyle.greenSoft, in: Capsule())
                Button { createDatabaseConnection = connection } label: {
                    Label("创建 Database", systemImage: "plus")
                }
                .buttonStyle(DeploySecondaryButtonStyle())
                .help("在 \(connection["name"].string) 连接的服务器上创建新数据库")
            }
            if !browserMessage.isEmpty {
                Text(browserMessage)
                    .font(.system(size: 11))
                    .foregroundStyle(.orange)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(11)
                    .background(Color.orange.opacity(0.08), in: RoundedRectangle(cornerRadius: 9))
            }
            HStack(alignment: .top, spacing: 0) {
                VStack(alignment: .leading, spacing: 12) {
                    HStack {
                        Text("数据表")
                            .font(.system(size: 12, weight: .semibold))
                            .foregroundStyle(DeployStyle.ink)
                        Spacer()
                        Text("\(tables.count)")
                            .font(.system(size: 11))
                            .foregroundStyle(DeployStyle.muted)
                    }
                    Picker("Schema", selection: $schema) {
                        if schemas.isEmpty { Text(loadingSchemas ? "正在读取…" : "暂无 Schema").tag("") }
                        ForEach(schemas, id: \.selfName) { item in
                            Text(item["name"].string).tag(item["name"].string)
                        }
                    }
                    .labelsHidden()
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .onChange(of: schema) { _ in loadTables(connection.id) }
                    Rectangle().fill(DeployStyle.line).frame(height: 1)
                    ScrollView(.vertical, showsIndicators: false) {
                        LazyVStack(spacing: 5) {
                            ForEach(tables, id: \.selfName) { table in
                                let isSelected = selectedTable == table["name"].string
                                Button {
                                    selectedTable = table["name"].string
                                    tab = 0
                                } label: {
                                    HStack(spacing: 9) {
                                        Image(systemName: table["type"].string == "VIEW" ? "eye" : "tablecells")
                                            .foregroundStyle(DeployStyle.green)
                                        Text(table["name"].string)
                                            .font(.system(size: 11, weight: isSelected ? .semibold : .regular))
                                            .foregroundStyle(DeployStyle.ink)
                                            .lineLimit(1)
                                        Spacer(minLength: 0)
                                    }
                                    .padding(.horizontal, 10)
                                    .frame(maxWidth: .infinity, minHeight: 34, alignment: .leading)
                                    .background(isSelected ? DeployStyle.greenSoft : Color.clear,
                                                in: RoundedRectangle(cornerRadius: 8))
                                    .contentShape(Rectangle())
                                }
                                .buttonStyle(.plain)
                                .accessibilityAddTraits(isSelected ? .isSelected : [])
                            }
                        }
                    }
                    .frame(height: 350)
                    if tables.isEmpty {
                        Text(loadingTables ? "正在读取数据表…" : schema.isEmpty ? "选择 Schema 后显示数据表" : "此 Schema 暂无数据表")
                            .font(.system(size: 11))
                            .foregroundStyle(DeployStyle.muted)
                    }
                }
                .padding(14)
                .frame(width: 235, alignment: .leading)
                Rectangle().fill(DeployStyle.line).frame(width: 1)
                tablePreview(connection.id)
                    .frame(maxWidth: .infinity, minHeight: 440, alignment: .topLeading)
            }
            .background(DeployStyle.canvas, in: RoundedRectangle(cornerRadius: 11))
            .overlay {
                RoundedRectangle(cornerRadius: 11)
                    .strokeBorder(DeployStyle.line, lineWidth: 1)
            }
        }
        .padding(18)
        .frame(maxWidth: .infinity, alignment: .leading)
        .deployCard(fill: DeployStyle.overviewPanel)
    }

    @ViewBuilder
    private func tablePreview(_ connectionID: String) -> some View {
        if selectedTable.isEmpty {
            VStack(spacing: 10) {
                Image(systemName: "tablecells")
                    .font(.system(size: 24, weight: .light))
                    .foregroundStyle(DeployStyle.green)
                    .frame(width: 54, height: 54)
                    .background(DeployStyle.greenSoft, in: RoundedRectangle(cornerRadius: 15))
                Text("选择一张表")
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundStyle(DeployStyle.ink)
                Text("查看数据、列定义与索引")
                    .font(.system(size: 11))
                    .foregroundStyle(DeployStyle.muted)
            }
            .frame(maxWidth: .infinity, minHeight: 440)
        } else {
            VStack(spacing: 0) {
                HStack(spacing: 12) {
                    Text(selectedTable)
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(DeployStyle.ink)
                        .lineLimit(1)
                    Spacer(minLength: 8)
                    Picker("内容", selection: $tab) {
                        Text("数据").tag(0)
                        Text("列").tag(1)
                        Text("索引").tag(2)
                    }
                    .pickerStyle(.segmented)
                    .frame(width: 220)
                }
                .padding(14)
                Rectangle().fill(DeployStyle.line).frame(height: 1)
                Group {
                    switch tab {
                    case 1: columnsView
                    case 2: indexesView
                    default: rowsView
                    }
                }
                .frame(maxWidth: .infinity, minHeight: 380)
            }
            .task(id: selectedTable) { loadTableDetail(connectionID) }
        }
    }

    private var columnsView: some View {
        ScrollView(.vertical) {
            LazyVStack(spacing: 0) {
                ForEach(columns, id: \.selfName) { column in
                    HStack(spacing: 10) {
                        Image(systemName: column["primaryKey"].bool ? "key.fill" : "circle.grid.2x2")
                            .foregroundStyle(column["primaryKey"].bool ? .orange : DeployStyle.green)
                            .frame(width: 18)
                        Text(column["name"].string)
                            .font(.system(size: 11, weight: .semibold, design: .monospaced))
                            .foregroundStyle(DeployStyle.ink)
                        Spacer()
                        Text(column["dataType"].string)
                            .font(.system(size: 11, design: .monospaced))
                            .foregroundStyle(DeployStyle.muted)
                        if !column["nullable"].bool {
                            Text("NOT NULL")
                                .font(.system(size: 9, weight: .semibold))
                                .foregroundStyle(DeployStyle.green)
                        }
                    }
                    .padding(.horizontal, 14)
                    .frame(minHeight: 42)
                    Rectangle().fill(DeployStyle.line).frame(height: 1)
                }
            }
        }
        .background(DeployStyle.overviewPanel)
    }

    private var indexesView: some View {
        ScrollView(.vertical) {
            LazyVStack(spacing: 0) {
                ForEach(indexes, id: \.selfName) { index in
                    HStack(spacing: 10) {
                        Image(systemName: "list.bullet.indent")
                            .foregroundStyle(DeployStyle.green)
                        Text(index["name"].string)
                            .font(.system(size: 11, weight: .semibold))
                            .foregroundStyle(DeployStyle.ink)
                        Spacer()
                        Text(index["columns"].array.map(\.string).joined(separator: ", "))
                            .font(.system(size: 11, design: .monospaced))
                            .foregroundStyle(DeployStyle.muted)
                        if index["unique"].bool {
                            Text("UNIQUE")
                                .font(.system(size: 9, weight: .semibold))
                                .foregroundStyle(DeployStyle.green)
                        }
                    }
                    .padding(.horizontal, 14)
                    .frame(minHeight: 42)
                    Rectangle().fill(DeployStyle.line).frame(height: 1)
                }
            }
        }
        .background(DeployStyle.overviewPanel)
    }

    private var rowsView: some View {
        VStack(spacing: 0) {
            if page["rows"].array.isEmpty {
                VStack(spacing: 8) {
                    Image(systemName: "tablecells")
                        .font(.system(size: 22, weight: .light))
                        .foregroundStyle(DeployStyle.green)
                    Text("当前页没有可显示的数据")
                        .font(.system(size: 12, weight: .semibold))
                        .foregroundStyle(DeployStyle.ink)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView([.horizontal, .vertical]) {
                    Grid(alignment: .leading, horizontalSpacing: 18, verticalSpacing: 8) {
                        GridRow {
                            ForEach(page["columns"].array, id: \.selfName) { column in
                                Button {
                                    let name = column["name"].string
                                    if sortColumn == name { sortDesc.toggle() }
                                    else { sortColumn = name; sortDesc = false }
                                    pageNumber = 1
                                    if let selected { loadRows(selected.id) }
                                } label: {
                                    HStack {
                                        Text(column["name"].string).fontWeight(.semibold)
                                        if sortColumn == column["name"].string {
                                            Image(systemName: sortDesc ? "arrow.down" : "arrow.up")
                                        }
                                    }
                                    .foregroundStyle(DeployStyle.ink)
                                    .frame(minWidth: 130, alignment: .leading)
                                }
                                .buttonStyle(.plain)
                            }
                        }
                        Divider()
                        ForEach(Array(page["rows"].array.enumerated()), id: \.offset) { _, row in
                            GridRow {
                                ForEach(page["columns"].array, id: \.selfName) { column in
                                    Text(row[column["name"].string].string)
                                        .font(.system(.caption, design: .monospaced))
                                        .foregroundStyle(DeployStyle.ink)
                                        .lineLimit(3)
                                        .textSelection(.enabled)
                                        .frame(minWidth: 130, alignment: .leading)
                                }
                            }
                        }
                    }
                    .padding(14)
                }
            }
            Divider()
            HStack {
                Button("上一页") {
                    pageNumber = max(1, pageNumber - 1)
                    if let selected { loadRows(selected.id) }
                }
                .disabled(pageNumber <= 1)
                Text("第 \(pageNumber) 页").foregroundStyle(DeployStyle.muted)
                Button("下一页") {
                    pageNumber += 1
                    if let selected { loadRows(selected.id) }
                }
                .disabled(!page["hasNext"].bool)
                Spacer()
                Text("只读 · 每页 50 行").font(.caption).foregroundStyle(DeployStyle.muted)
            }
            .padding(10)
            .background(DeployStyle.overviewPanel)
        }
        .background(DeployStyle.overviewPanel)
    }

    private func loadSchemas(_ id: String, selecting preferredName: String? = nil, reloadSelectedTables: Bool = false) {
        Task {
            loadingSchemas = true
            browserMessage = ""
            do {
                let loaded = try await NativeBridge.call("ListDatabaseSchemas", [id]).array
                guard selectedID == id else { return }
                loadingSchemas = false
                schemas = loaded
                let nextSchema = preferredName.flatMap { name in loaded.first { $0["name"].string == name }?["name"].string }
                    ?? loaded.first?["name"].string ?? ""
                if nextSchema.isEmpty {
                    schema = ""
                    tables = []
                } else if schema == nextSchema {
                    if reloadSelectedTables { loadTables(id) }
                } else {
                    schema = nextSchema
                }
            } catch {
                guard selectedID == id else { return }
                loadingSchemas = false
                schemas = []
                tables = []
                browserMessage = "无法读取 Schema：\(error.localizedDescription)"
            }
        }
    }
    private func loadTables(_ id: String) {
        guard !schema.isEmpty else { return }
        let requestedSchema = schema
        Task {
            loadingTables = true
            do {
                let loaded = try await NativeBridge.call("ListDatabaseTables", [id, requestedSchema]).array
                guard selectedID == id, schema == requestedSchema else { return }
                loadingTables = false
                tables = loaded
                selectedTable = ""
                browserMessage = ""
            } catch {
                guard selectedID == id, schema == requestedSchema else { return }
                loadingTables = false
                tables = []
                selectedTable = ""
                browserMessage = "无法读取数据表：\(error.localizedDescription)"
            }
        }
    }
    private func testConnection(_ id: String) {
        Task {
            testingConnection = true
            connectionMessage = "正在测试数据库连接…"
            defer { testingConnection = false }
            do {
                _ = try await NativeBridge.call("TestSavedDatabaseConnection", [id])
                guard selectedID == id else { return }
                connectionMessage = "数据库连接成功。"
                await model.refresh()
                loadSchemas(id, selecting: schema, reloadSelectedTables: true)
            } catch {
                guard selectedID == id else { return }
                connectionMessage = "连接失败：\(error.localizedDescription)"
                await model.refresh()
            }
        }
    }
    private func loadTableDetail(_ id: String) {
        guard !selectedTable.isEmpty else { return }
        Task {
            columns = (await model.perform("GetDatabaseTableColumns", [id, schema, selectedTable], refreshAfter: false) ?? J(nil)).array
            indexes = (await model.perform("GetDatabaseTableIndexes", [id, schema, selectedTable], refreshAfter: false) ?? J(nil)).array
            pageNumber = 1
            sortColumn = ""
            sortDesc = false
            loadRows(id)
        }
    }
    private func loadRows(_ id: String) {
        Task {
            let query: [String: Any] = ["page": pageNumber, "pageSize": 50, "sortColumn": sortColumn, "sortDesc": sortDesc]
            page = await model.perform("GetDatabaseTableRows", [id, schema, selectedTable, query], refreshAfter: false) ?? J(nil)
        }
    }
}

private extension J {
    var selfName: String { self["name"].string }
}

private func databaseSourceLabel(_ source: String) -> String {
    switch source {
    case "self_deployed": "自部署"
    case "cloud": "云数据库"
    default: "待标注"
    }
}

struct DatabaseFormView: View {
    @Environment(\.dismiss) private var dismiss
    let connection: J?
    let onSaved: (J) -> Void
    @State private var name: String
    @State private var driver: String
    @State private var host: String
    @State private var port: String
    @State private var databaseName: String
    @State private var username: String
    @State private var password = ""
    @State private var sslMode: String
    @State private var deploymentEnvironment: String
    @State private var source: String
    private let managedInstanceID: String
    @State private var testMessage = ""
    @State private var testSucceeded = false
    @State private var isTesting = false
    @State private var isSaving = false

    init(connection: J?, instance: J? = nil, registeredService: J? = nil, onSaved: @escaping (J) -> Void) {
        self.connection = connection
        self.onSaved = onSaved
        managedInstanceID = instance?.id ?? connection?["managedInstanceId"].string ?? ""
        let currentSource = connection?["source"].string ?? ""
        let origin = connection ?? instance ?? registeredService
        let endpoint = registeredService?["nodes"][0]
        _source = State(initialValue: instance != nil || registeredService != nil ? "self_deployed" :
                        currentSource.isEmpty ? "unspecified" : currentSource)
        _name = State(initialValue: origin?["name"].string ?? "")
        _driver = State(initialValue: (connection ?? instance)?["driver"].string ?? registeredService?["kind"].string ?? "postgres")
        _host = State(initialValue: connection?["host"].string ?? instance?["listenIp"].string ?? endpoint?["host"].string ?? "")
        _port = State(initialValue: (connection ?? instance)?["port"].string ?? endpoint?["port"].string ?? "5432")
        _databaseName = State(initialValue: (connection ?? instance)?["databaseName"].string ?? "")
        _username = State(initialValue: connection?["username"].string ?? instance?["appUsername"].string ?? "")
        _sslMode = State(initialValue: connection?["sslMode"].string ?? (instance == nil ? "require" : "disable"))
        _deploymentEnvironment = State(initialValue: origin?.deploymentEnvironment ?? "default")
    }

    private var input: [String: Any] {
        ["name": name.trimmingCharacters(in: .whitespacesAndNewlines),
         "driver": driver,
         "host": host.trimmingCharacters(in: .whitespacesAndNewlines),
         "port": Int(port) ?? 0,
         "databaseName": databaseName.trimmingCharacters(in: .whitespacesAndNewlines),
         "username": username.trimmingCharacters(in: .whitespacesAndNewlines),
         "password": password,
         "sslMode": sslMode, "environment": deploymentEnvironment, "source": source,
         "managedInstanceId": source == "self_deployed" ? managedInstanceID : ""]
    }

    private var canSave: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
        !host.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
        !username.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
        (Int(port).map { (1...65535).contains($0) } ?? false)
    }

    private var databaseNamePrompt: String {
        if source == "self_deployed" && !managedInstanceID.isEmpty {
            return "留空使用实例的数据库名"
        }
        return driver == "postgres" ? "留空使用 postgres 默认库" : "要访问的数据库"
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 14) {
                Image(systemName: "externaldrive")
                    .font(.system(size: 20, weight: .medium))
                    .foregroundStyle(DeployStyle.green)
                    .frame(width: 48, height: 48)
                    .background(DeployStyle.greenSoft, in: RoundedRectangle(cornerRadius: 13))
                VStack(alignment: .leading, spacing: 5) {
                    Text(connection == nil ? "添加数据库连接" : "编辑数据库连接")
                        .font(.system(size: 21, weight: .bold))
                        .foregroundStyle(DeployStyle.ink)
                    Text("配置 PostgreSQL 或 MySQL 的只读数据访问。")
                        .font(.system(size: 12))
                        .foregroundStyle(DeployStyle.muted)
                }
                Spacer()
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(DeployStyle.overviewHeader)

            ScrollView(.vertical, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 14) {
                    VStack(alignment: .leading, spacing: 15) {
                        SectionHeading("连接信息", "设置名称、数据库类型和远程地址")
                        HStack(alignment: .top, spacing: 16) {
                            VStack(alignment: .leading, spacing: 7) {
                                Text("名称").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                TextField("例如 生产 MySQL", text: $name)
                                    .textFieldStyle(.roundedBorder)
                            }
                            VStack(alignment: .leading, spacing: 7) {
                                Text("驱动").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                Picker("驱动", selection: $driver) {
                                    Text("PostgreSQL").tag("postgres")
                                    Text("MySQL / MariaDB").tag("mysql")
                                }
                                .labelsHidden()
                                .frame(maxWidth: .infinity, alignment: .leading)
                            }
                        }
                        HStack(alignment: .top, spacing: 16) {
                            VStack(alignment: .leading, spacing: 7) {
                                Text("主机地址").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                TextField("域名或 IP 地址", text: $host)
                                    .textFieldStyle(.roundedBorder)
                            }
                            VStack(alignment: .leading, spacing: 7) {
                                Text("端口").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                TextField(driver == "mysql" ? "3306" : "5432", text: $port)
                                    .textFieldStyle(.roundedBorder)
                            }
                            .frame(width: 120)
                        }
                        VStack(alignment: .leading, spacing: 7) {
                            Text("数据库名（可选）")
                                .font(.system(size: 12, weight: .semibold))
                                .foregroundStyle(DeployStyle.ink)
                            TextField(databaseNamePrompt, text: $databaseName)
                                .textFieldStyle(.roundedBorder)
                                .accessibilityLabel("数据库名（可选）")
                        }
                    }
                    .padding(16)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .deployCard(fill: DeployStyle.overviewPanel)

                    VStack(alignment: .leading, spacing: 15) {
                        SectionHeading("只读账号", "凭据加密保存")
                        HStack(alignment: .top, spacing: 16) {
                            VStack(alignment: .leading, spacing: 7) {
                                Text("用户名").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                TextField("数据库登录用户", text: $username)
                                    .textFieldStyle(.roundedBorder)
                            }
                            VStack(alignment: .leading, spacing: 7) {
                                Text("密码").font(.system(size: 12, weight: .semibold)).foregroundStyle(DeployStyle.ink)
                                AppCredentialField("输入数据库密码", text: $password,
                                                   saved: SavedCredential("database", entry: connection))
                            }
                        }
                        HStack(spacing: 12) {
                            Text("TLS 加密")
                                .font(.system(size: 12, weight: .semibold))
                                .foregroundStyle(DeployStyle.ink)
                            Spacer()
                            Picker("环境", selection: $deploymentEnvironment) {
                                ForEach(DeploymentEnvironmentLabel.values, id: \.self) { value in
                                    Text(DeploymentEnvironmentLabel.name(value)).tag(value)
                                }
                            }
                            Picker("TLS 加密", selection: $sslMode) {
                                Text("要求加密").tag("require")
                                Text("关闭").tag("disable")
                            }
                            .labelsHidden()
                            .frame(width: 150)
                        }
                        Picker("数据库来源", selection: $source) {
                            Text("待标注").tag("unspecified")
                            Text("自部署").tag("self_deployed")
                            Text("云数据库").tag("cloud")
                        }
                        if connection != nil {
                            Label("密码留空时保留已保存的凭据。", systemImage: "key.horizontal")
                                .font(.system(size: 11))
                                .foregroundStyle(DeployStyle.muted)
                        }
                    }
                    .padding(16)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .deployCard(fill: DeployStyle.overviewPanel)
                }
                .padding(.horizontal, 24)
                .padding(.vertical, 16)
            }
            .background(DeployStyle.canvas)
            .disabled(isSaving)

            Rectangle().fill(DeployStyle.line).frame(height: 1)
            if !testMessage.isEmpty {
                Label(testMessage, systemImage: isTesting ? "arrow.triangle.2.circlepath" : testSucceeded ? "checkmark.circle.fill" : "exclamationmark.circle.fill")
                    .font(.system(size: 11))
                    .foregroundStyle(testSucceeded ? DeployStyle.green : DeployStyle.ink)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 24)
                    .padding(.vertical, 9)
                    .background(testSucceeded ? DeployStyle.greenSoft : DeployStyle.overviewHeader)
                    .accessibilityAddTraits(.updatesFrequently)
            }
            HStack {
                Button {
                    guard canSave else {
                        testSucceeded = false
                        testMessage = "请填写名称、地址、端口和用户名后再测试。"
                        return
                    }
                    Task {
                        isTesting = true
                        testSucceeded = false
                        testMessage = "正在测试数据库连接…"
                        defer { isTesting = false }
                        do {
                            _ = try await NativeBridge.call("TestDatabaseConnection", [input])
                            testSucceeded = true
                            testMessage = "数据库连接成功。"
                        } catch {
                            testMessage = "连接失败：\(error.localizedDescription)"
                        }
                    }
                } label: {
                    if isTesting { ProgressView().controlSize(.small) }
                    Text(isTesting ? "正在测试…" : "测试连接")
                }
                .buttonStyle(DeploySecondaryButtonStyle())
                .disabled(isTesting || isSaving)
                Spacer()
                Button("取消") { dismiss() }
                    .buttonStyle(DeploySecondaryButtonStyle())
                    .keyboardShortcut(.cancelAction)
                    .disabled(isSaving)
                Button {
                    let values = input
                    isSaving = true
                    testMessage = ""
                    Task {
                        defer { isSaving = false }
                        do {
                            let saved: J
                            if let connection {
                                saved = try await NativeBridge.call("UpdateDatabaseConnection", [connection.id, values])
                            } else {
                                saved = try await NativeBridge.call("CreateDatabaseConnection", [values])
                            }
                            onSaved(saved)
                        } catch {
                            testSucceeded = false
                            testMessage = "保存失败：\(error.localizedDescription)"
                        }
                    }
                } label: {
                    if isSaving { ProgressView().controlSize(.small) }
                    Text(isSaving ? "正在测试并保存…" : "保存")
                }
                .buttonStyle(DeployPrimaryButtonStyle())
                .keyboardShortcut(.defaultAction)
                .disabled(!canSave || isTesting || isSaving)
                .opacity(canSave && !isTesting && !isSaving ? 1 : 0.5)
            }
            .padding(.horizontal, 24)
            .padding(.vertical, 16)
            .background(DeployStyle.overviewPanel)
        }
        .frame(width: 680, height: 640)
        .environment(\.colorScheme, .light)
        .interactiveDismissDisabled(isSaving)
        .onChange(of: driver) { newDriver in
            if newDriver == "mysql" && port == "5432" { port = "3306" }
            if newDriver == "postgres" && port == "3306" { port = "5432" }
        }
    }
}
