import SwiftUI
import AppKit

struct SavedCredential: Hashable {
    let kind: String
    let id: String
    let field: String

    init(_ kind: String, _ id: String = "", _ field: String = "") {
        self.kind = kind
        self.id = id
        self.field = field
    }

    init?(_ kind: String, entry: J?, field: String = "", configuredKey: String = "credentialConfigured") {
        guard let entry, entry[configuredKey].bool else { return nil }
        self.init(kind, entry.id, field)
    }
}

struct AppCredentialField: View {
    let title: String
    @Binding var text: String
    var prompt: Text? = nil
    var saved: SavedCredential? = nil
    var focus: FocusState<Bool>.Binding? = nil

    @State private var showingInput = false
    @State private var restoreInputFocus = false
    @FocusState private var inputFocused: Bool

    init(_ title: String, text: Binding<String>, prompt: Text? = nil, saved: SavedCredential? = nil,
         focus: FocusState<Bool>.Binding? = nil) {
        self.title = title
        self._text = text
        self.prompt = prompt
        self.saved = saved
        self.focus = focus
    }

    var body: some View {
        let fieldFocus = focus ?? $inputFocused
        HStack(spacing: AppSpacing.xs) {
            Group {
                if showingInput {
                    TextField(title, text: $text, prompt: prompt)
                        .onAppear { refocusInput(fieldFocus) }
                } else {
                    SecureField(title, text: $text, prompt: prompt)
                        .onAppear { refocusInput(fieldFocus) }
                }
            }
            .textFieldStyle(.roundedBorder)
            .focused(fieldFocus)

            if let saved, text.isEmpty {
                SavedCredentialEye(title: title, reference: saved)
                    .id(saved)
            } else {
                let label = showingInput ? "隐藏输入值" : "显示输入值"
                Button {
                    fieldFocus.wrappedValue = false
                    restoreInputFocus = true
                    showingInput.toggle()
                } label: {
                    Image(systemName: showingInput ? "eye.slash" : "eye")
                        .frame(width: 19, height: 19)
                }
                .buttonStyle(.borderless)
                .help(label)
                .accessibilityLabel(label)
                .disabled(text.isEmpty)
            }
        }
        .onChange(of: text.isEmpty) { empty in
            if empty { showingInput = false }
        }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didResignActiveNotification)) { _ in
            showingInput = false
        }
    }

    private func refocusInput(_ fieldFocus: FocusState<Bool>.Binding) {
        guard restoreInputFocus else { return }
        restoreInputFocus = false
        DispatchQueue.main.async {
            if NSApplication.shared.isActive {
                fieldFocus.wrappedValue = true
            }
        }
    }
}

struct SavedCredentialEye: View {
    let title: String
    let reference: SavedCredential
    @State private var showing = false

    var body: some View {
        let label = showing ? "隐藏已保存的\(title)" : "查看已保存的\(title)"
        Button {
            showing.toggle()
        } label: {
            Image(systemName: showing ? "eye.slash" : "eye")
                .frame(width: 19, height: 19)
        }
        .buttonStyle(.borderless)
        .help(label)
        .accessibilityLabel(label)
        .popover(isPresented: $showing, arrowEdge: .bottom) {
            SavedCredentialContents(reference: reference)
        }
        .onChange(of: reference) { _ in showing = false }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didResignActiveNotification)) { _ in
            showing = false
        }
    }
}

private struct SavedCredentialContents: View {
    let reference: SavedCredential
    @State private var value: String?
    @State private var errorMessage = ""

    var body: some View {
        Group {
            if let value {
                ScrollView {
                    Text(value)
                        .font(.system(.body, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .frame(maxHeight: 96)
                .fixedSize(horizontal: false, vertical: true)
            } else if !errorMessage.isEmpty {
                Text(errorMessage).foregroundStyle(DeployStyle.ink)
            } else {
                ProgressView("正在读取凭据…").controlSize(.small)
            }
        }
        .frame(width: 280, alignment: .leading)
        .padding(AppSpacing.md)
        .task {
            do {
                let response = try await NativeBridge.call("RevealSavedCredential",
                                                           [reference.kind, reference.id, reference.field], timeoutSeconds: 20)
                guard !Task.isCancelled else { return }
                value = response.string
            } catch {
                guard !Task.isCancelled else { return }
                errorMessage = error.localizedDescription
            }
        }
        .onDisappear { value = nil }
    }
}

struct ManagedDatabaseCredentialButtons: View {
    let instanceID: String

    var body: some View {
        HStack(spacing: AppSpacing.md) {
            HStack(spacing: AppSpacing.xs) {
                Text("管理员密码")
                SavedCredentialEye(title: "管理员密码", reference: SavedCredential("managed_database", instanceID, "admin"))
            }
            HStack(spacing: AppSpacing.xs) {
                Text("应用账号密码")
                SavedCredentialEye(title: "应用账号密码", reference: SavedCredential("managed_database", instanceID, "app"))
            }
        }
    }
}

private struct AppCredentialFieldPreview: PreviewProvider {
    private struct Example: View {
        @State private var password = ""

        var body: some View {
            AppCredentialField("密码", text: $password)
                .frame(width: 280)
                .padding(AppSpacing.md)
        }
    }

    static var previews: some View {
        Example()
    }
}
