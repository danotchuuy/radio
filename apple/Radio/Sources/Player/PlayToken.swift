import Foundation

/// The current tokens of one play session.
///
/// - `current`, the play token, goes in `Authorization: Bearer` on playlist and key requests.
/// - `segment`, the segment token (`scp: "seg"`), goes only in the `?st=` query of segment URLs.
///   The Worker refuses it as a bearer token, so one read from a log cannot fetch the key.
///
/// Both expire together, and a heartbeat that renews returns both.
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

    var current: String { lock.lock(); defer { lock.unlock() }; return token }
    var segment: String? { lock.lock(); defer { lock.unlock() }; return segmentToken }
    var expiry: Date? { lock.lock(); defer { lock.unlock() }; return expiresAt }

    /// Applies a heartbeat response; true when the tokens changed. A renewal expiring no later
    /// than the tokens held is ignored (responses can arrive out of order).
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
}
