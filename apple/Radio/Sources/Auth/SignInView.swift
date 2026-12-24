import AuthenticationServices
import SwiftUI

/// Every way to sign in that the site offers (`Site.signInMethods`). The first sign-in creates
/// the account, as on the website.
struct SignInView: View {
    @EnvironmentObject private var session: SessionModel
    @Environment(\.webAuthenticationSession) private var webAuth
    @Environment(\.dismiss) private var dismiss
    @Environment(\.colorScheme) private var colorScheme

    @State private var email = ""
    @State private var sentTo: String?
    @State private var code = ""
    @State private var busy = false
    @State private var error: String?
    @State private var appleNonce = ""

    private static let providerNames = ["google": "Google", "discord": "Discord"]

    var body: some View {
        NavigationStack {
            Form {
                if !session.siteName.isEmpty {
                    Section {
                        Text(session.siteName).font(.title2.bold())
                        if let tagline = session.site?.tagline, !tagline.isEmpty {
                            Text(tagline).foregroundStyle(.secondary)
                        }
                    }
                }
                if let sentTo {
                    codeSection(sentTo)
                } else {
                    emailSection
                    providersSection
                }
                if let error {
                    Section { Text(error).foregroundStyle(.red) }
                }
                Section {
                    Text("There are no passwords. Signing in for the first time creates your account. By continuing you confirm that you are at least \(session.site?.minimumAge ?? 13) years old and accept the terms and the privacy policy.")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                    Link("Terms", destination: session.api.baseURL.appending(path: "legal/terms"))
                    Link("Privacy policy", destination: session.api.baseURL.appending(path: "legal/privacy"))
                }
            }
            .formStyle(.grouped)
            .navigationTitle("Sign In")
            #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
            }
            .disabled(busy)
            .sheet(item: $session.pendingSignup) { _ in
                SignupConfirmView()
            }
            .onChange(of: session.signedIn) { _, signedIn in
                if signedIn { dismiss() }
            }
        }
    }

    // MARK: Email

    private var emailSection: some View {
        Section("Email") {
            TextField("name@example.com", text: $email)
                .textContentType(.emailAddress)
                .autocorrectionDisabled()
                #if os(iOS)
                .keyboardType(.emailAddress)
                .textInputAutocapitalization(.never)
                #endif
                .onSubmit(sendCode)
            Button(action: sendCode) {
                Label("Email me a sign-in code", systemImage: "envelope")
            }
            .disabled(!looksLikeEmail(email))
        }
    }

    private func codeSection(_ address: String) -> some View {
        Section {
            Text("We have sent a 6-digit code to \(address). It works once and expires after 10 minutes.")
            TextField("Code", text: $code)
                .textContentType(.oneTimeCode)
                #if os(iOS)
                .keyboardType(.numberPad)
                #endif
                .onSubmit(finishCode)
            Button("Sign in", action: finishCode)
                .disabled(code.filter(\.isNumber).count != 6)
            Button("Send a new code", action: sendCode)
            Button("Use a different address") { sentTo = nil; code = "" }
        } header: {
            Text("Check your email")
        }
    }

    private func sendCode() {
        let address = (sentTo ?? email).trimmingCharacters(in: .whitespaces)
        guard looksLikeEmail(address) else { return }
        run {
            try await session.emailStart(address)
            sentTo = address
        }
    }

    private func finishCode() {
        guard let sentTo else { return }
        run { try await session.emailFinish(email: sentTo, code: code.filter(\.isNumber)) }
    }

    // MARK: Providers

    @ViewBuilder
    private var providersSection: some View {
        let methods = session.methods
        let others = methods.filter { Self.providerNames[$0] != nil }
        if methods.contains("apple") || !others.isEmpty || methods.contains("twitch") {
            Section("Or continue with") {
                if methods.contains("apple") {
                    SignInWithAppleButton(.continue) { request in
                        appleNonce = PKCE.randomBase64URL(bytes: 32)
                        request.requestedScopes = [.fullName, .email]
                        request.nonce = PKCE.hashedNonce(appleNonce)
                    } onCompletion: { result in
                        appleCompleted(result)
                    }
                    .signInWithAppleButtonStyle(colorScheme == .dark ? .white : .black)
                    .frame(height: 44)
                }
                ForEach(others, id: \.self) { p in
                    Button("Continue with \(Self.providerNames[p] ?? p)") { webSignIn(p) }
                }
                if methods.contains("twitch") {
                    Button("Log in with Twitch") { webSignIn("twitch") }
                    Text("For accounts that have linked Twitch on the website. Twitch cannot create a new account.")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                }
            }
        }
    }

    private func webSignIn(_ provider: String) {
        let start = session.webSignInStart(provider: provider)
        run {
            let callback: URL
            do {
                callback = try await webAuth.authenticate(using: start.url, callbackURLScheme: AppConfig.authScheme)
            } catch let e as ASWebAuthenticationSessionError where e.code == .canceledLogin {
                return
            }
            try await session.webSignInFinish(callback: callback, verifier: start.verifier)
        }
    }

    private func appleCompleted(_ result: Result<ASAuthorization, Error>) {
        switch result {
        case .success(let auth):
            guard let credential = auth.credential as? ASAuthorizationAppleIDCredential else { return }
            let nonce = appleNonce
            run { try await session.appleNative(credential: credential, rawNonce: nonce) }
        case .failure(let e):
            if (e as? ASAuthorizationError)?.code == .canceled { return }
            error = e.localizedDescription
        }
    }

    private func run(_ work: @escaping () async throws -> Void) {
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do { try await work() } catch { self.error = error.localizedDescription }
        }
    }
}

func looksLikeEmail(_ s: String) -> Bool {
    let t = s.trimmingCharacters(in: .whitespaces)
    guard let at = t.firstIndex(of: "@"), at != t.startIndex else { return false }
    let domain = t[t.index(after: at)...]
    return domain.contains(".") && !domain.hasPrefix(".") && !domain.hasSuffix(".") && !t.contains(" ")
}

/// A new account from Sign in with Apple: keep Apple's address (a private relay one works), or
/// type another and the code emailed to it.
struct SignupConfirmView: View {
    @EnvironmentObject private var session: SessionModel
    @Environment(\.dismiss) private var dismiss
    @State private var email = ""
    @State private var codeSent = false
    @State private var code = ""
    @State private var busy = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                if let p = session.pendingSignup {
                    Section {
                        Text("You are signing up with Apple\(p.name.isEmpty ? "" : " as \(p.name)"). Your account uses this email address for receipts, sign-in codes and confirmations.")
                        TextField("Email for your account", text: $email)
                            .textContentType(.emailAddress)
                            .autocorrectionDisabled()
                            #if os(iOS)
                            .textInputAutocapitalization(.never)
                            #endif
                            .disabled(codeSent)
                        Text(same(p) ? "Verified by Apple." : "We will email a code to this address to check it is yours.")
                            .font(.footnote)
                            .foregroundStyle(.secondary)
                    }
                    if codeSent {
                        Section("Code from the email") {
                            TextField("6 digits", text: $code)
                                .textContentType(.oneTimeCode)
                            Button("Create my account") { run { try await session.finishSignupCode(email: email, code: code.filter(\.isNumber)) } }
                            Button("Use a different address") { codeSent = false; code = "" }
                        }
                    } else {
                        Section {
                            Button(same(p) ? "Create my account" : "Email me a code") {
                                run { codeSent = try await session.finishSignup(email: email.trimmingCharacters(in: .whitespaces)) }
                            }
                            .disabled(!looksLikeEmail(email))
                        }
                    }
                    if let error { Section { Text(error).foregroundStyle(.red) } }
                }
            }
            .formStyle(.grouped)
            .navigationTitle("Create your account")
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { session.pendingSignup = nil; dismiss() }
                }
            }
            .disabled(busy)
            .onAppear { email = session.pendingSignup?.email ?? "" }
        }
    }

    private func same(_ p: PendingSignup) -> Bool {
        email.trimmingCharacters(in: .whitespaces).lowercased() == p.email.lowercased()
    }

    private func run(_ work: @escaping () async throws -> Void) {
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do { try await work() } catch { self.error = error.localizedDescription }
        }
    }
}

extension PendingSignup: Identifiable {
    var id: String { ticket }
}
