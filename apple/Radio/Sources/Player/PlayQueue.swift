import Foundation

/// The list of tracks to play and where playback is in it. Pure logic, so it is unit tested.
struct PlayQueue: Equatable {
    enum Repeat: String, CaseIterable { case off, all, one }

    private(set) var tracks: [Track] = []
    private(set) var index: Int?
    var repeatMode: Repeat = .off

    var current: Track? { index.map { tracks[$0] } }
    var isEmpty: Bool { tracks.isEmpty }
    /// The tracks after the current one, in order.
    var upNext: ArraySlice<Track> { index.map { tracks[($0 + 1)...] } ?? tracks[...] }

    /// Replaces the queue with `tracks` (live ones only) and starts at `start`.
    mutating func replace(with tracks: [Track], startingAt start: Track?) {
        self.tracks = tracks.filter(\.isLive)
        if let start, let i = self.tracks.firstIndex(where: { $0.id == start.id }) {
            index = i
        } else {
            index = self.tracks.isEmpty ? nil : 0
        }
    }

    /// Puts `track` right after the current one.
    mutating func playNext(_ track: Track) {
        guard track.isLive else { return }
        guard let i = index else { replace(with: [track], startingAt: track); return }
        tracks.insert(track, at: i + 1)
    }

    /// Adds `track` at the end.
    mutating func append(_ track: Track) {
        guard track.isLive else { return }
        tracks.append(track)
        if index == nil { index = tracks.count - 1 }
    }

    mutating func remove(at i: Int) {
        guard tracks.indices.contains(i) else { return }
        tracks.remove(at: i)
        guard let cur = index else { return }
        if tracks.isEmpty { index = nil } else if i < cur { index = cur - 1 } else if i == cur { index = min(cur, tracks.count - 1) }
    }

    mutating func jump(to i: Int) {
        guard tracks.indices.contains(i) else { return }
        index = i
    }

    /// Moves on when a track ends by itself: repeat-one plays it again, and repeat-all wraps around.
    /// Returns false at the end of the queue.
    mutating func advanceAfterFinish() -> Bool {
        if repeatMode == .one, index != nil { return true }
        return next()
    }

    /// The next-track button: always moves on (repeat-one does not hold it back).
    @discardableResult
    mutating func next() -> Bool {
        guard let i = index else { return false }
        if i + 1 < tracks.count { index = i + 1; return true }
        if repeatMode != .off, !tracks.isEmpty { index = 0; return true }
        return false
    }

    /// The previous-track button moves back (wrapping with repeat-all); false at the start.
    @discardableResult
    mutating func previous() -> Bool {
        guard let i = index else { return false }
        if i > 0 { index = i - 1; return true }
        if repeatMode == .all, !tracks.isEmpty { index = tracks.count - 1; return true }
        return false
    }

    mutating func clear() {
        tracks = []
        index = nil
    }
}
