import AuthenticationServices
import Foundation
import SwiftUI

/// The signed-in state and every way of signing in (docs/api.md, "Native apps").
@MainActor
final class SessionModel: ObservableObject {
    @Published private(set) var site: Site?
    @Published private(set) var user: User?
    @Published private(set) var loaded = false
    /// A new account from native Sign in with Apple, waiting for its address to be confirmed.
    @Published var pendingSignup: PendingSignup?

    private(set) var api: APIClient
    private let keychain: Keychain

    init(keychain: Keychain = .session) {
        self.keychain = keychain
        api = APIClient(baseURL: AppConfig.baseURL, token: keychain.read())
        api.onSessionEnded = { [weak self] in
            Task { @MainActor in self?.forget() }
        }
    }

    var signedIn: Bool { user != nil }
    var siteName: String { site?.name ?? "" }
    var methods: [String] { site?.signInMethods ?? ["email"] }

    /// Loads the site and, with a saved session, who is signed in.
    func load() async {
        if let s = try? await api.site() { site = s }
        if api.sessionToken != nil {
            do { user = try await api.me().user } catch let e as APIError where e.status == 401 { forget() } catch {}
        }
        loaded = true
    }

    /// Points the app at another server (debug builds): signs out, since a session belongs to one site.
    func switchServer(to url: URL?) async {
        await signOut()
        #if DEBUG
        if let url { UserDefaults.standard.set(url.absoluteString, forKey: AppConfig.serverOverrideKey) } else {
            UserDefaults.standard.removeObject(forKey: AppConfig.serverOverrideKey)
        }
        #endif
        let old = api.onSessionEnded
        api = APIClient(baseURL: AppConfig.baseURL, token: nil)
        api.onSessionEnded = old
        site = nil
        loaded = false
        await load()
    }

    private func adopt(_ s: AppSession) {
        keychain.write(s.sessionToken)
        api.sessionToken = s.sessionToken
        user = s.me.user
        pendingSignup = nil
    }

    private func forget() {
        keychain.delete()
        api.sessionToken = nil
        user = nil
    }

    // MARK: Email

    func emailStart(_ email: String) async throws {
        struct B: Encodable { let email: String; let app = true }
        try await api.call("POST", "api/auth/email/start", B(email: email))
    }

    func emailFinish(email: String, code: String) async throws {
        struct B: Encodable { let email: String; let code: String; let app = true; let device: String }
        adopt(try await api.post("api/auth/email/finish", B(email: email, code: code, device: AppConfig.deviceName)))
    }

    // MARK: Sign-in sheet (Google, Discord, Twitch, and Apple on the Mac without a native sheet)

    /// The address the sign-in sheet opens, and the verifier the exchange needs.
    func webSignInStart(provider: String) -> (url: URL, verifier: String) {
        let verifier = PKCE.verifier()
        var c = URLComponents(url: api.baseURL.appending(path: "api/auth/oauth/\(provider)/start"), resolvingAgainstBaseURL: false)!
        c.queryItems = [URLQueryItem(name: "app", value: "1"),
                        URLQueryItem(name: "code_challenge", value: PKCE.challenge(for: verifier)),
                        URLQueryItem(name: "code_challenge_method", value: "S256")]
        return (c.url!, verifier)
    }

    /// Finishes a sheet sign-in from the callback URL it ended at.
    func webSignInFinish(callback: URL, verifier: String) async throws {
        switch AuthCallback(url: callback, scheme: AppConfig.authScheme) {
        case .code(let code)?:
            struct B: Encodable { let code: String; let codeVerifier: String; let device: String }
            adopt(try await api.post("api/auth/app/exchange", B(code: code, codeVerifier: verifier, device: AppConfig.deviceName)))
        case .error(let e)?:
            throw APIError(status: 0, code: e, message: AuthCallback.message(for: e))
        case nil:
            throw APIError(status: 0, code: "invalid", message: AuthCallback.message(for: ""))
        }
    }

    // MARK: Sign in with Apple (native)

    /// Answers 202 with a ticket for a new account; then `pendingSignup` is set.
    func appleNative(credential: ASAuthorizationAppleIDCredential, rawNonce: String) async throws {
        guard let idToken = credential.identityToken.flatMap({ String(data: $0, encoding: .utf8) }),
              let code = credential.authorizationCode.flatMap({ String(data: $0, encoding: .utf8) }) else {
            throw APIError(status: 0, code: "invalid", message: "Apple did not return a sign-in. Try again.")
        }
        struct Name: Encodable { let givenName: String; let familyName: String }
        struct B: Encodable { let identityToken: String; let authorizationCode: String; let nonce: String; let fullName: Name?; let device: String }
        let name = credential.fullName.map { Name(givenName: $0.givenName ?? "", familyName: $0.familyName ?? "") }
        let r = try api.request("POST", "api/auth/apple/native",
                                body: B(identityToken: idToken, authorizationCode: code, nonce: rawNonce, fullName: name, device: AppConfig.deviceName))
        let (data, status) = try await api.send(r)
        if status == 202 {
            struct Started: Decodable { let signup: PendingSignup }
            pendingSignup = try JSON.decoder.decode(Started.self, from: data).signup
        } else {
            adopt(try JSON.decoder.decode(AppSession.self, from: data))
        }
    }

    /// Creates the pending account with the address Apple gave, or emails a code to another one.
    /// Returns true when a code was sent.
    func finishSignup(email: String) async throws -> Bool {
        guard let p = pendingSignup else { return false }
        struct B: Encodable { let email: String; let device: String }
        let r = try api.request("POST", "api/auth/signup", body: B(email: email, device: AppConfig.deviceName),
                                headers: ["X-Signup-Ticket": p.ticket])
        let (data, status) = try await api.send(r)
        if status == 202 { return true }
        adopt(try JSON.decoder.decode(AppSession.self, from: data))
        return false
    }

    func finishSignupCode(email: String, code: String) async throws {
        guard let p = pendingSignup else { return }
        struct B: Encodable { let email: String; let code: String; let device: String }
        adopt(try await api.post("api/auth/signup/code", B(email: email, code: code, device: AppConfig.deviceName),
                                 headers: ["X-Signup-Ticket": p.ticket]))
    }

    // MARK: Signing out and deleting the account

    func signOut() async {
        if api.sessionToken != nil { try? await api.call("POST", "api/auth/logout") }
        forget()
    }

    func refreshMe() async {
        guard api.sessionToken != nil else { return }
        if let u = try? await api.me().user { user = u }
    }

    /// Emails a link that confirms this session; deleting the account needs one from the last few minutes.
    func requestConfirmation() async throws {
        try await api.call("POST", "api/auth/confirm/start")
    }

    /// Deletes the account. 403 `confirmation_required` until the emailed link has been opened.
    func deleteAccount() async throws {
        try await api.call("DELETE", "api/me")
        forget()
    }
}
