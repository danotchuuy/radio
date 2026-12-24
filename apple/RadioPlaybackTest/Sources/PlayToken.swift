import Foundation

/// The current playback token of one play session. The resource loader reads it for every
/// playlist and key request; heartbeats replace it when the server sends a renewed one.
final class PlayToken: @unchecked Sendable {
    private let lock = NSLock()
    private var token: String
    private var expiresAt: Date?

    init(token: String, expiresAt: Date?) {
        self.token = token
        self.expiresAt = expiresAt
    }

    var current: String {
        lock.lock(); defer { lock.unlock() }
        return token
    }

    var expiry: Date? {
        lock.lock(); defer { lock.unlock() }
        return expiresAt
    }

    /// Applies a heartbeat response. Returns true when the token changed.
    ///
    /// The server includes a token only near expiry, so an empty response keeps the current one.
    /// A token that expires no later than the one held is ignored: responses can arrive out of
    /// order, and an older renewal must never replace a newer one.
    @discardableResult
    func apply(_ hb: HeartbeatResponse) -> Bool {
        guard let new = hb.token, !new.isEmpty else { return false }
        lock.lock(); defer { lock.unlock() }
        if let have = expiresAt, let next = hb.expiresAt, next <= have { return false }
        token = new
        expiresAt = hb.expiresAt ?? expiresAt
        return true
    }

    /// Whether the token has expired at `now` (unknown expiry counts as valid).
    func isExpired(at now: Date) -> Bool {
        guard let e = expiry else { return false }
        return now >= e
    }
}
