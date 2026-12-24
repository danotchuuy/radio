import Foundation

/// Build-time settings (Config/*.xcconfig → Info.plist), with a debug-only override of the server.
enum AppConfig {
    /// The URL scheme a sign-in started by the app returns to (the server's APP_AUTH_CALLBACK_SCHEME).
    static var authScheme: String {
        (Bundle.main.object(forInfoDictionaryKey: "RadioAuthScheme") as? String) ?? "com.danotchuuy.radio"
    }

    /// The site's address: RADIO_BASE_URL, or in debug builds the address chosen in Account.
    static var baseURL: URL {
        #if DEBUG
        if let s = UserDefaults.standard.string(forKey: serverOverrideKey), let u = URL(string: s), u.scheme != nil {
            return u
        }
        #endif
        return builtInBaseURL
    }

    static var builtInBaseURL: URL {
        let s = (Bundle.main.object(forInfoDictionaryKey: "RadioBaseURL") as? String) ?? ""
        return URL(string: s) ?? URL(string: "http://localhost:8080")!
    }

    static let serverOverrideKey = "serverOverride"

    /// The name a session is listed under in the account's sessions.
    static var deviceName: String {
        #if os(iOS)
        return "iPhone app"
        #else
        return "Mac app"
        #endif
    }
}

/// Media addresses may be relative to the site (`/media/...`); AsyncImage needs absolute ones.
func absoluteURL(_ url: URL?) -> URL? {
    guard let url else { return nil }
    if url.scheme != nil { return url }
    return URL(string: url.relativeString, relativeTo: AppConfig.baseURL)?.absoluteURL
}

/// A link into the app: `scheme://artist/<slug>`, `scheme://release/<id>[?play=1]`,
/// `scheme://signin`, `scheme://player`. `scheme://auth/...` belongs to the sign-in sheet.
enum DeepLink: Equatable {
    case artist(String)
    case release(String, play: Bool)
    case signIn
    case player

    init?(url: URL, scheme: String = AppConfig.authScheme) {
        guard url.scheme?.lowercased() == scheme.lowercased(), let host = url.host else { return nil }
        let parts = url.pathComponents.filter { $0 != "/" }
        let play = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems?.contains { $0.name == "play" && $0.value == "1" } ?? false
        switch (host, parts.count) {
        case ("artist", 1): self = .artist(parts[0])
        case ("release", 1): self = .release(parts[0], play: play)
        case ("signin", 0): self = .signIn
        case ("player", 0): self = .player
        default: return nil
        }
    }
}
