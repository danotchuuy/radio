import Foundation

/// The current tokens of one play session.
///
/// - `current`, the play token, goes in `Authorization: Bearer` on playlist and key requests (the
///   resource loader reads it for every one).
/// - `segment`, the segment token (`scp: "seg"`), goes only in the `?st=` query of segment URLs.
///   The Worker refuses it as a bearer token and refuses the play token in `st`, so a token read
///   from a CDN log cannot fetch the key.
///
/// Both have the same expiry, and a heartbeat that renews returns both, so they are replaced together.
final class PlayToken: @unchecked Sendable {
    private let lock = NSLock()
    private var token: String
    private var segmentToken: String?
    private var expiresAt: Date?

    init(token: String, segmentToken: String?, expiresAt: Date?) {
        self.token = token
        self.segmentToken = segmentToken
        self.expiresAt = expiresAt
    }

    var current: String {
        lock.lock(); defer { lock.unlock() }
        return token
    }

    /// The segment token, or nil when the server gave none (segment URLs then carry no token).
    var segment: String? {
        lock.lock(); defer { lock.unlock() }
        return segmentToken
    }

    var expiry: Date? {
        lock.lock(); defer { lock.unlock() }
        return expiresAt
    }

    /// Applies a heartbeat response. Returns true when the tokens changed.
    ///
    /// The server includes tokens only near expiry, so an empty response keeps the current ones.
    /// A renewal that expires no later than the tokens held is ignored: responses can arrive out
    /// of order, and an older renewal must never replace a newer one. A renewal without a segment
    /// token clears it rather than keep one that would expire before the play token.
    @discardableResult
    func apply(_ hb: HeartbeatResponse) -> Bool {
        guard let new = hb.token, !new.isEmpty else { return false }
        lock.lock(); defer { lock.unlock() }
        if let have = expiresAt, let next = hb.expiresAt, next <= have { return false }
        token = new
        segmentToken = hb.segmentToken.flatMap { $0.isEmpty ? nil : $0 }
        expiresAt = hb.expiresAt ?? expiresAt
        return true
    }

    /// Whether the tokens have expired at `now` (unknown expiry counts as valid).
    func isExpired(at now: Date) -> Bool {
        guard let e = expiry else { return false }
        return now >= e
    }
}
