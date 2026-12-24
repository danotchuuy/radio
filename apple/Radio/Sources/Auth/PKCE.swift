import CryptoKit
import Foundation

/// RFC 7636 PKCE with S256, and the nonce for native Sign in with Apple.
enum PKCE {
    /// 32 random bytes, base64url: 43 unreserved characters.
    static func verifier() -> String { randomBase64URL(bytes: 32) }

    /// base64url(sha256(verifier)), no padding.
    static func challenge(for verifier: String) -> String {
        base64URL(Data(SHA256.hash(data: Data(verifier.utf8))))
    }

    static func randomBase64URL(bytes: Int) -> String {
        var data = Data(count: bytes)
        _ = data.withUnsafeMutableBytes { SecRandomCopyBytes(kSecRandomDefault, bytes, $0.baseAddress!) }
        return base64URL(data)
    }

    static func base64URL(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    /// What goes in Apple's request for a raw nonce: hex(sha256(raw)). The raw value goes to the server.
    static func hashedNonce(_ raw: String) -> String {
        SHA256.hash(data: Data(raw.utf8)).map { String(format: "%02x", $0) }.joined()
    }
}

/// Reads where a sign-in started by the app ended: `scheme://auth/callback?code=` or `?error=`.
enum AuthCallback: Equatable {
    case code(String)
    case error(String)

    init?(url: URL, scheme: String) {
        guard url.scheme?.lowercased() == scheme.lowercased(), url.host == "auth", url.path == "/callback",
              let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems else { return nil }
        if let e = items.first(where: { $0.name == "error" })?.value, !e.isEmpty {
            self = .error(e)
        } else if let c = items.first(where: { $0.name == "code" })?.value, !c.isEmpty {
            self = .code(c)
        } else {
            return nil
        }
    }

    /// What the person is told for each /auth/error code (the website's wording).
    static func message(for code: String) -> String {
        switch code {
        case "invalid_state": return "The sign-in took too long. Try again."
        case "provider_denied": return "The sign-in was cancelled before it finished. Nothing was changed."
        case "provider_error": return "The sign-in service did not answer properly. Try again in a moment, or use your email instead."
        case "email_unverified": return "That account’s email address has not been verified with the sign-in service, so it cannot be used here."
        case "conflict": return "That account is already linked to a different person here, or your account already has another one from the same service."
        case "not_linked": return "That Twitch account is not linked to an account here. Sign in another way, then link Twitch from your account settings on the website."
        default: return "Something went wrong while signing in. Try again in a moment."
        }
    }
}
