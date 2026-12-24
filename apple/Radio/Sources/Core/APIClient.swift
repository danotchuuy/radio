import Foundation

/// An error the site or the edge Worker answered with (`{"error":{"code","message"}}`).
struct APIError: LocalizedError, Equatable {
    var status: Int
    var code: String
    var message: String
    var retryAfter: TimeInterval?

    var errorDescription: String? { message }
}

/// Talks to the site's /api. A signed-in app sends its session as `Authorization: Bearer`;
/// requests without a session send the CSRF header like the website (docs/api.md, "Native apps").
final class APIClient: @unchecked Sendable {
    let baseURL: URL
    private let session: URLSession
    private let lock = NSLock()
    private var token: String?
    /// Called (on any thread) when the server says the session has ended.
    var onSessionEnded: (@Sendable () -> Void)?

    init(baseURL: URL, token: String?, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.token = token
        self.session = session
    }

    var sessionToken: String? {
        get { lock.lock(); defer { lock.unlock() }; return token }
        set { lock.lock(); token = newValue; lock.unlock() }
    }

    func request(_ method: String, _ path: String, query: [String: String] = [:], body: Encodable? = nil,
                 headers: [String: String] = [:]) throws -> URLRequest {
        var c = URLComponents(url: baseURL.appending(path: path), resolvingAgainstBaseURL: false)!
        if !query.isEmpty { c.queryItems = query.sorted { $0.key < $1.key }.map { URLQueryItem(name: $0.key, value: $0.value) } }
        var r = URLRequest(url: c.url!)
        r.httpMethod = method
        r.setValue("application/json", forHTTPHeaderField: "Accept")
        if let token = sessionToken {
            r.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        } else if method != "GET" {
            r.setValue("radio", forHTTPHeaderField: "X-Requested-With")
        }
        if let body {
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = try JSONEncoder().encode(AnyEncodable(body))
        } else if method != "GET" {
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = Data("{}".utf8)
        }
        for (k, v) in headers { r.setValue(v, forHTTPHeaderField: k) }
        return r
    }

    /// Sends a request and returns the body and status (2xx only; other statuses throw APIError).
    func send(_ r: URLRequest) async throws -> (Data, Int) {
        let (data, resp) = try await session.data(for: r)
        guard let http = resp as? HTTPURLResponse else { throw URLError(.badServerResponse) }
        if let e = Self.error(http, data) {
            if e.status == 401, r.value(forHTTPHeaderField: "Authorization") != nil { onSessionEnded?() }
            throw e
        }
        return (data, http.statusCode)
    }

    func get<T: Decodable>(_ path: String, query: [String: String] = [:], headers: [String: String] = [:], as: T.Type = T.self) async throws -> T {
        let (data, _) = try await send(request("GET", path, query: query, headers: headers))
        return try JSON.decoder.decode(T.self, from: data)
    }

    func post<T: Decodable>(_ path: String, _ body: Encodable? = nil, headers: [String: String] = [:], as: T.Type = T.self) async throws -> T {
        let (data, _) = try await send(request("POST", path, body: body, headers: headers))
        return try JSON.decoder.decode(T.self, from: data)
    }

    /// A POST or DELETE whose answer has no body worth reading (204, 202).
    func call(_ method: String, _ path: String, _ body: Encodable? = nil) async throws {
        _ = try await send(request(method, path, body: body))
    }

    static func error(_ http: HTTPURLResponse, _ data: Data) -> APIError? {
        guard !(200..<300).contains(http.statusCode) else { return nil }
        struct Body: Decodable { struct E: Decodable { let code: String; let message: String }; let error: E }
        let e = try? JSONDecoder().decode(Body.self, from: data)
        return APIError(status: http.statusCode,
                        code: e?.error.code ?? "http_\(http.statusCode)",
                        message: e?.error.message ?? HTTPURLResponse.localizedString(forStatusCode: http.statusCode),
                        retryAfter: http.value(forHTTPHeaderField: "Retry-After").flatMap(TimeInterval.init))
    }
}

/// Lets `request` take any Encodable body.
private struct AnyEncodable: Encodable {
    let value: Encodable
    init(_ value: Encodable) { self.value = value }
    func encode(to encoder: Encoder) throws { try value.encode(to: encoder) }
}

// MARK: - Routes

extension APIClient {
    func site() async throws -> Site { try await get("api/site") }
    func me() async throws -> Me { try await get("api/me") }

    func recentReleases(genre: String?) async throws -> [Release] {
        try await get("api/browse/recent", query: genre.map { ["genre": $0] } ?? [:], as: Page<Release>.self).items
    }
    func genres() async throws -> [GenreCount] { try await get("api/genres", as: Items<GenreCount>.self).items }
    func search(_ q: String) async throws -> SearchResults { try await get("api/search", query: ["q": q]) }
    func artist(slug: String) async throws -> ArtistPage { try await get("api/artists/\(slug)") }
    func release(id: String) async throws -> Release { try await get("api/releases/\(id)") }

    func play(trackID: String) async throws -> PlayGrant {
        try await post("api/play/\(trackID)", ["device": AppConfig.deviceName])
    }
    func heartbeat(sessionID: String, positionMs: Int, segment: Int) async throws -> HeartbeatResponse {
        struct B: Encodable { let positionMs: Int; let segment: Int }
        return try await post("api/play/sessions/\(sessionID)/heartbeat", B(positionMs: positionMs, segment: segment))
    }
    func endPlay(sessionID: String) async throws { try await call("POST", "api/play/sessions/\(sessionID)/end") }
}
