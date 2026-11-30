import AppKit
import Combine
import Foundation

enum AppSection: String, CaseIterable, Identifiable {
    case overview, deployments, servers, baseServices, domains, projects, registries, databases, settings
    var id: String { rawValue }
    var title: String {
        switch self {
        case .overview: "总览"
        case .deployments: "部署"
        case .servers: "服务器"
        case .baseServices: "基础服务"
        case .domains: "域名"
        case .projects: "项目"
        case .registries: "镜像仓库"
        case .databases: "数据库"
        case .settings: "设置"
        }
    }
    var symbol: String {
        switch self {
        case .overview: "square.grid.2x2"
        case .deployments: "shippingbox"
        case .servers: "server.rack"
        case .baseServices: "square.stack.3d.up"
        case .domains: "globe"
        case .projects: "folder"
        case .registries: "archivebox"
        case .databases: "externaldrive"
        case .settings: "gearshape"
        }
    }
}

@MainActor
final class AppModel: ObservableObject {
    @Published var section: AppSection = .overview
    @Published var overview = J(nil)
    @Published var deployments: [J] = []
    @Published var servers: [J] = []
    @Published var baseServices: [J] = []
    @Published var selectedBaseServiceID = ""
    @Published var domains: [J] = []
    @Published var dnsConnections: [J] = []
    @Published var projects: [J] = []
    @Published var registries: [J] = []
    @Published var databases: [J] = []
    private var deploymentLoadRevision = 0
    private var baseServiceLoadRevision = 0
    private var databaseSaveRevision = 0
    @Published var error: String?
    @Published var busy = false
    @Published var ready = false
    @Published private(set) var manualRefreshInProgress = false
    @Published private(set) var manualRefreshRevision = 0
    @Published var domainDataLoading = false
    @Published var sharedMode = "local"
    @Published var sharedUnlocked = false
    @Published var sharedSyncError = ""
    @Published var sharedCursor = 0
    @Published var sharedUpToDate = false
    @Published var sharedLastSyncAt = ""
    @Published var sharedSyncDetail = ""
    @Published var sharedSyncInProgress = false
    @Published var openSharedSettings = false

    func refreshFromUser() async -> Bool {
        guard !manualRefreshInProgress else { return false }
        manualRefreshInProgress = true
        defer { manualRefreshInProgress = false }
        let dataRefreshed = await refresh()
        manualRefreshRevision += 1
        if !sharedSyncError.isEmpty {
            error = "同步检查失败：\(sharedSyncError)"
        }
        return dataRefreshed
    }

    func start() async {
        if ready { return }
        for _ in 0..<40 {
            do {
                // A local database read confirms the backend is ready without
                // waiting for overview work or the remote shared service.
                projects = try await NativeBridge.call("ListProjects").array
                ready = true
                await refresh()
                return
            } catch {
                try? await Task.sleep(nanoseconds: 150_000_000)
            }
        }
        error = "无法连接 iDeploy 后台服务。请重新打开应用。"
    }

    @discardableResult
    func refresh() async -> Bool {
        busy = true
        defer { busy = false }
        let loaded = await loadLocalData()
        let shared = await refreshSharedWorkspace()
        if shared {
            // Sync may have applied remote changes to the local database.
            return await loadLocalData()
        }
        return loaded
    }

    func loadBaseServices() async {
        baseServiceLoadRevision += 1
        let revision = baseServiceLoadRevision
        do {
            let loaded = try await NativeBridge.call("ListBaseServices").array
            guard revision == baseServiceLoadRevision, !Task.isCancelled else { return }
            baseServices = loaded
        } catch {
            if revision == baseServiceLoadRevision && !Task.isCancelled {
                self.error = error.localizedDescription
            }
        }
    }

    func openBaseService(_ id: String) {
        selectedBaseServiceID = id
        section = .baseServices
    }

    func applySavedBaseService(_ service: J) {
        baseServiceLoadRevision += 1
        if service["sharedSyncPending"].bool { sharedUpToDate = false }
        if let index = baseServices.firstIndex(where: { $0.id == service.id }) {
            baseServices[index] = service
        } else {
            baseServices.append(service)
        }
    }

    func applySavedDatabaseConnection(_ connection: J) {
        databaseSaveRevision += 1
        let updated = databases.filter { $0.id != connection.id } + [connection]
        databases = updated.sorted {
            let order = $0["name"].string.caseInsensitiveCompare($1["name"].string)
            if order == .orderedSame { return $0["createdAt"].string < $1["createdAt"].string }
            return order == .orderedAscending
        }
    }

    func refreshDeployments() async throws {
        deploymentLoadRevision += 1
        let revision = deploymentLoadRevision
        let loaded = try await NativeBridge.call("ListDeployments").array
        guard deploymentLoadRevision == revision, !Task.isCancelled else { return }
        deployments = loaded
    }

    private func refreshSharedWorkspace() async -> Bool {
        sharedSyncInProgress = true
        defer { sharedSyncInProgress = false }
        var shared = false
        do {
            let status = try await NativeBridge.call("GetSharedWorkspaceStatus")
            sharedMode = status["mode"].string
            sharedUnlocked = status["unlocked"].bool
            if sharedMode == "shared" {
                shared = true
                if sharedUnlocked {
                    let next = try await NativeBridge.call("ReconcileSharedWorkspace", timeoutSeconds: 120)
                    sharedCursor = next["cursor"].int
                } else {
                    _ = try await NativeBridge.call("SyncSharedWorkspace", timeoutSeconds: 90)
                    sharedCursor = status["cursor"].int
                }
                let health = try await NativeBridge.call("GetSharedSyncHealth", timeoutSeconds: 35)
                sharedUpToDate = health["upToDate"].bool
                sharedLastSyncAt = health["lastSyncAt"].string
                sharedSyncDetail = health["detail"].string
            } else {
                sharedUpToDate = false
                sharedLastSyncAt = ""
                sharedSyncDetail = ""
            }
            sharedSyncError = ""
        } catch {
            sharedSyncError = error.localizedDescription
            sharedUpToDate = false
        }
        return shared
    }

    private func loadLocalData() async -> Bool {
        for attempt in 0..<16 {
            do {
                try await refreshDeployments()
                servers = try await NativeBridge.call("ListServers").array
                if section == .baseServices { await loadBaseServices() }
                domains = try await NativeBridge.call("ListDomains").array
                dnsConnections = try await NativeBridge.call("ListDNSConnections").array
                projects = try await NativeBridge.call("ListProjects").array
                registries = try await NativeBridge.call("ListRegistries").array
                let saveRevision = databaseSaveRevision
                let connections = try await NativeBridge.call("ListDatabaseConnections").array
                if saveRevision == databaseSaveRevision {
                    databases = connections
                }
                overview = try await NativeBridge.call("GetOverview")
                return true
            } catch {
                let retryable = (error as? BridgeError).map {
                    ["无法连接 iDeploy 后台服务", "后台服务没有响应", "发送请求失败"].contains($0.message)
                } ?? false
                if retryable && attempt < 15 && !Task.isCancelled {
                    try? await Task.sleep(nanoseconds: 200_000_000)
                    continue
                }
                self.error = error.localizedDescription
                return false
            }
        }
        return false
    }

    @discardableResult
    func perform(_ method: String, _ args: [Any] = [], refreshAfter: Bool = true) async -> J? {
        busy = true
        defer { busy = false }
        do {
            let result = try await NativeBridge.call(method, args)
            if refreshAfter { await refresh() }
            return result
        } catch {
            self.error = error.localizedDescription
            return nil
        }
    }
}
