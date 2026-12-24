import SwiftUI

/// Who is signed in, the membership, signing out and deleting the account. Memberships are not
/// sold in the app: it only says whether one is active.
struct AccountView: View {
    @EnvironmentObject private var session: SessionModel
    @State private var showSignIn = false
    @State private var confirmDelete = false
    @State private var note: String?
    @State private var busy = false
    #if DEBUG
    @State private var server = AppConfig.baseURL.absoluteString
    #endif

    var body: some View {
        Form {
            if let u = session.user {
                Section {
                    LabeledContent("Name", value: u.displayName)
                    LabeledContent("Email", value: u.email)
                }
                Section("Membership") {
                    if let m = u.membership, m.active {
                        LabeledContent("Status", value: "Active")
                        if let end = m.currentPeriodEnd {
                            LabeledContent(m.cancelAtPeriodEnd ? "Ends" : "Renews", value: end.formatted(date: .abbreviated, time: .omitted))
                        }
                    } else {
                        Text("No active membership. You can still play previews and music an artist has opened to you.")
                            .foregroundStyle(.secondary)
                    }
                }
                Section {
                    Button("Sign Out") { Task { await session.signOut() } }
                }
                Section {
                    Button("Delete Account", role: .destructive) { confirmDelete = true }
                } footer: {
                    Text("Deleting your account cancels any membership and removes your personal data. For your safety we first email you a link to confirm it is you.")
                }
            } else {
                Section {
                    Text(session.siteName.isEmpty ? "Sign in to play full tracks." : "Sign in to \(session.siteName) to play full tracks.")
                    Button("Sign In") { showSignIn = true }
                        .buttonStyle(.borderedProminent)
                }
            }
            if let note {
                Section { Text(note) }
            }
            #if DEBUG
            Section("Server (debug builds)") {
                TextField("https://…", text: $server)
                    .autocorrectionDisabled()
                    #if os(iOS)
                    .textInputAutocapitalization(.never)
                    .keyboardType(.URL)
                    #endif
                HStack {
                    Button("Use") { Task { await session.switchServer(to: URL(string: server)) } }
                    Spacer()
                    Button("Reset") {
                        Task {
                            await session.switchServer(to: nil)
                            server = AppConfig.baseURL.absoluteString
                        }
                    }
                }
            }
            #endif
        }
        .formStyle(.grouped)
        .navigationTitle("Account")
        .disabled(busy)
        .refreshable { await session.refreshMe() }
        .sheet(isPresented: $showSignIn) { SignInView() }
        .confirmationDialog("Delete your account?", isPresented: $confirmDelete, titleVisibility: .visible) {
            Button("Delete Account", role: .destructive) { deleteAccount() }
        } message: {
            Text("This cannot be undone.")
        }
    }

    /// Deletes straight away when the session was confirmed recently; otherwise emails the link and
    /// asks to try again after opening it.
    private func deleteAccount() {
        busy = true
        note = nil
        Task {
            defer { busy = false }
            do {
                try await session.deleteAccount()
            } catch let e as APIError where e.code == "confirmation_required" {
                do {
                    try await session.requestConfirmation()
                    note = "We have emailed you a link. Open it on this device or any other, then choose Delete Account again within a few minutes."
                } catch {
                    note = error.localizedDescription
                }
            } catch {
                note = error.localizedDescription
            }
        }
    }
}
