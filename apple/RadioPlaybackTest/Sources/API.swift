import Foundation

struct PlayGrant: Decodable {
    let sessionId: String
    let playlistUrl: URL
    let token: String
    /// For segment URLs' `?st=` only; never sent as a bearer token.
    let segmentToken: String?
    let expiresAt: Date
    let heartbeatSeconds: Int
}

struct HeartbeatResponse: Decodable, Equatable {
    var token: String?
    var segmentToken: String?
    var expiresAt: Date?
}

struct TrackInfo: Decodable {
    struct Artist: Decodable { let name: String }
    let id: String
    let title: String
    let artist: Artist
    let artworkUrl: URL?
}

/// An error the site or the edge Worker answered with.
struct APIError: LocalizedError {
    let status: Int
    let code: String
    let message: String
    var retryAfter: TimeInterval?

    var errorDescription: String? { "\(status) \(code): \(message)" }

    /// What a listener is told, by status (docs/api.md, "Play sessions" and "Edge Worker statuses").
    var advice: String {
        switch status {
        case 401: return "Not signed in, or the session or playback token expired. Sign in again."
        case 402: return "This track needs a membership."
        case 403: return code == "confirmation_required" ? "Confirm it is you on the website first." : "Not allowed (token for another track, or no access)."
        case 404: return "The track is not playable (removed, withdrawn or not found)."
        case 409: return "The play session already ended. Start the track again."
        case 429: return retryAfter.map { "Too many requests: retry in \(Int($0)) s." } ?? "Too many plays at once on this account. Stop playing elsewhere and try again."
        default: return message
        }
    }
}

enum JSON {
    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { dec in
            let s = try dec.singleValueContainer().decode(String.self)
            let f = ISO8601DateFormatter()
            f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            if let date = f.date(from: s) { return date }
            f.formatOptions = [.withInternetDateTime]
            if let date = f.date(from: s) { return date }
            throw DecodingError.dataCorrupted(.init(codingPath: dec.codingPath, debugDescription: "bad date \(s)"))
        }
        return d
    }()
}

/// Talks to the site's /api with the app's session token (`Authorization: Bearer`).
struct SiteAPI {
    let baseURL: URL
    let sessionToken: String
    var session: URLSession = .shared

    private func request(_ method: String, _ path: String, body: [String: Any]? = nil) -> URLRequest {
        var r = URLRequest(url: baseURL.appending(path: path))
        r.httpMethod = method
        r.setValue("Bearer \(sessionToken)", forHTTPHeaderField: "Authorization")
        r.setValue("application/json", forHTTPHeaderField: "Accept")
        if method != "GET" {
            // The CSRF guard asks every state-changing /api request for it.
            r.setValue("radio", forHTTPHeaderField: "X-Requested-With")
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = try? JSONSerialization.data(withJSONObject: body ?? [:])
        }
        return r
    }

    private func send<T: Decodable>(_ r: URLRequest, as: T.Type) async throws -> T {
        let (data, resp) = try await session.data(for: r)
        try Self.check(resp, data)
        return try JSON.decoder.decode(T.self, from: data)
    }

    static func check(_ resp: URLResponse, _ data: Data) throws {
        guard let http = resp as? HTTPURLResponse else { return }
        guard (200..<300).contains(http.statusCode) else {
            struct Body: Decodable { struct E: Decodable { let code: String; let message: String }; let error: E }
            let e = try? JSONDecoder().decode(Body.self, from: data)
            let retry = http.value(forHTTPHeaderField: "Retry-After").flatMap(TimeInterval.init)
            throw APIError(status: http.statusCode, code: e?.error.code ?? "http_\(http.statusCode)",
                           message: e?.error.message ?? HTTPURLResponse.localizedString(forStatusCode: http.statusCode),
                           retryAfter: retry)
        }
    }

    func play(trackID: String) async throws -> PlayGrant {
        try await send(request("POST", "api/play/\(trackID)", body: ["device": deviceName]), as: PlayGrant.self)
    }

    func heartbeat(sessionID: String, positionMs: Int, segment: Int) async throws -> HeartbeatResponse {
        try await send(request("POST", "api/play/sessions/\(sessionID)/heartbeat",
                               body: ["positionMs": positionMs, "segment": segment]), as: HeartbeatResponse.self)
    }

    func end(sessionID: String) async throws {
        let (data, resp) = try await session.data(for: request("POST", "api/play/sessions/\(sessionID)/end"))
        try Self.check(resp, data)
    }

    func track(id: String) async throws -> TrackInfo {
        try await send(request("GET", "api/tracks/\(id)"), as: TrackInfo.self)
    }

    private var deviceName: String {
        #if os(iOS)
        return "Playback Test (iOS)"
        #else
        return "Playback Test (macOS)"
        #endif
    }
}
