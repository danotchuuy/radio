import AVFoundation
import Combine
import Foundation
import MediaPlayer

/// What to play: a track on the site (through POST /api/play), or, for the local loader test,
/// a playlist URL and play token given directly.
struct PlaybackSettings {
    var baseURL: String
    var sessionToken: String
    var trackID: String
    var mode: SegmentMode
    var direct: Bool
    var directPlaylist: String
    var directToken: String
    var directSegmentToken: String
}

@MainActor
final class PlaybackController: ObservableObject {
    @Published private(set) var state = "Stopped"
    @Published private(set) var lines: [String] = []
    @Published private(set) var position: Double = 0
    @Published private(set) var duration: Double = 0
    @Published private(set) var isPlaying = false
    @Published private(set) var title = ""
    @Published private(set) var renewals = 0

    private let player = AVPlayer()
    private var loader: HLSResourceLoader?
    private var token: PlayToken?
    private var api: SiteAPI?
    private var grant: PlayGrant?
    private var heartbeatTask: Task<Void, Never>?
    private var observers: [NSKeyValueObservation] = []
    private var notes: [NSObjectProtocol] = []
    private var timeObserver: Any?
    private var lastStatusLog = Date.distantPast
    private let nowPlaying = NowPlaying()
    private var renewTask: Task<Void, Never>?

    init() {
        player.automaticallyWaitsToMinimizeStalling = true
        nowPlaying.attach(
            play: { [weak self] in self?.resume() },
            pause: { [weak self] in self?.pause() },
            seek: { [weak self] t in self?.seek(to: t) },
            skip: { [weak self] in self?.stop(reason: "skipped") }
        )
    }

    func log(_ s: String) {
        let stamp = Date().formatted(.dateTime.hour(.twoDigits(amPM: .omitted)).minute().second())
        let line = "\(stamp) \(s)"
        print("[playbacktest] \(line)")
        lines.append(line)
        if lines.count > 300 { lines.removeFirst(lines.count - 300) }
    }

    // MARK: Start and stop

    func start(_ s: PlaybackSettings) async {
        stop(reason: "restart")
        state = "Starting"
        configureAudioSession()
        let playlistURL: URL
        do {
            if s.direct {
                guard let u = URL(string: s.directPlaylist) else { throw APIError(status: 0, code: "invalid", message: "Bad playlist URL") }
                playlistURL = u
                // Local test only: with -directTTL N each token is "<token>.<expiry>" (the test
                // server checks the expiry), and -directRenewEvery M replaces both like a heartbeat.
                let d = UserDefaults.standard
                let ttl = d.double(forKey: "directTTL"), every = d.double(forKey: "directRenewEvery")
                let mint = { (t: String) in ttl > 0 ? "\(t).\(Int(Date().timeIntervalSince1970 + ttl))" : t }
                let seg = s.directSegmentToken.isEmpty ? nil : s.directSegmentToken
                if seg == nil && s.mode != .loader && s.mode != .redirect {
                    log("warning: no segment token: segment requests will be refused")
                }
                let tok = PlayToken(token: mint(s.directToken), segmentToken: seg.map(mint),
                                    expiresAt: ttl > 0 ? Date().addingTimeInterval(ttl) : nil)
                token = tok
                if every > 0 {
                    renewTask = Task { [weak self] in
                        while !Task.isCancelled {
                            try? await Task.sleep(for: .seconds(every))
                            guard !Task.isCancelled else { return }
                            let hb = HeartbeatResponse(token: mint(s.directToken), segmentToken: seg.map(mint),
                                                       expiresAt: Date().addingTimeInterval(ttl))
                            if tok.apply(hb) {
                                self?.renewals += 1
                                self?.log("simulated renewal: token \(tok.current), segment token \(tok.segment ?? "-")")
                            }
                        }
                    }
                }
                title = "Local test stream"
                log("direct: \(u.absoluteString), segments \(s.mode.rawValue)")
            } else {
                guard let base = URL(string: s.baseURL) else { throw APIError(status: 0, code: "invalid", message: "Bad base URL") }
                let api = SiteAPI(baseURL: base, sessionToken: s.sessionToken)
                self.api = api
                let g = try await api.play(trackID: s.trackID)
                grant = g
                playlistURL = g.playlistUrl
                token = PlayToken(token: g.token, segmentToken: g.segmentToken, expiresAt: g.expiresAt)
                if g.segmentToken == nil { log("warning: the grant has no segmentToken: segment requests will be refused") }
                log("play: session \(g.sessionId), token expires \(g.expiresAt.formatted(date: .omitted, time: .standard)), heartbeat \(g.heartbeatSeconds) s")
                Task { await loadTrackInfo(api: api, id: s.trackID) }
            }
        } catch let e as APIError {
            state = "Error: \(e.advice)"
            log("play failed: \(e.localizedDescription)")
            return
        } catch {
            state = "Error: \(error.localizedDescription)"
            log("play failed: \(error.localizedDescription)")
            return
        }

        let loader = HLSResourceLoader(token: token!, mode: s.mode) { [weak self] msg in
            Task { @MainActor in self?.log(msg) }
        }
        self.loader = loader
        let asset = AVURLAsset(url: PlaylistRewriter.toCustom(playlistURL))
        asset.resourceLoader.setDelegate(loader, queue: loader.queue)
        let item = AVPlayerItem(asset: asset)
        // 0 lets AVPlayer choose (it buffered a whole 3-minute track in about 10 s in the test).
        item.preferredForwardBufferDuration = UserDefaults.standard.double(forKey: "forwardBuffer")
        observe(item)
        player.replaceCurrentItem(with: item)
        player.play()
        startHeartbeats()
    }

    func resume() { player.play() }
    func pause() { player.pause() }

    func seek(to seconds: Double) {
        log("seek to \(Int(seconds)) s")
        player.seek(to: CMTime(seconds: seconds, preferredTimescale: 1000), toleranceBefore: .zero, toleranceAfter: .zero) { [weak self] done in
            Task { @MainActor in self?.log("seek \(done ? "finished" : "interrupted") at \(Int(self?.player.currentTime().seconds ?? 0)) s") }
        }
    }

    /// Stops playback and ends the session. Skipping and stopping both end it; replaying the
    /// track starts a new session.
    func stop(reason: String) {
        heartbeatTask?.cancel()
        heartbeatTask = nil
        renewTask?.cancel()
        renewTask = nil
        player.pause()
        player.replaceCurrentItem(with: nil)
        observers = []
        notes.forEach(NotificationCenter.default.removeObserver)
        notes = []
        if let t = timeObserver { player.removeTimeObserver(t); timeObserver = nil }
        if let g = grant, let api {
            let id = g.sessionId
            Task { [weak self] in
                do {
                    try await api.end(sessionID: id)
                    self?.log("end: session \(id) ended (\(reason))")
                } catch {
                    self?.log("end failed: \(error.localizedDescription)")
                }
            }
        }
        if let l = loader {
            let counts = l.queue.sync { l.counts }
            if !counts.isEmpty { log("loader requests: \(counts.sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }.joined(separator: " "))") }
        }
        grant = nil
        loader = nil
        token = nil
        isPlaying = false
        if state != "Starting" && !state.hasPrefix("Error") { state = "Stopped" }
        nowPlaying.clear()
    }

    // MARK: Heartbeats

    /// Heartbeats go every `heartbeatSeconds`, only while audio is actually playing. A renewed
    /// token in the response replaces the current one for the loader's next request.
    private func startHeartbeats() {
        guard let g = grant, let api else { return }
        heartbeatTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(g.heartbeatSeconds))
                guard let self, !Task.isCancelled else { return }
                guard self.player.timeControlStatus == .playing else { continue }
                let pos = self.player.currentTime().seconds
                let seg = PlaylistRewriter.segmentIndex(at: pos, durations: self.loader.map { l in l.queue.sync { l.segmentDurations } } ?? [])
                do {
                    let hb = try await api.heartbeat(sessionID: g.sessionId, positionMs: Int(pos * 1000), segment: seg)
                    if self.token?.apply(hb) == true {
                        self.renewals += 1
                        self.log("heartbeat: tokens renewed\(hb.segmentToken == nil ? " (no segment token in the response)" : ""), now expire \(hb.expiresAt?.formatted(date: .omitted, time: .standard) ?? "?")")
                    }
                } catch let e as APIError {
                    self.log("heartbeat failed: \(e.localizedDescription)")
                    switch e.status {
                    case 404, 409, 401, 403:
                        self.state = "Error: \(e.advice)"
                        self.grant = e.status == 409 ? nil : self.grant // an ended session needs no end call
                        self.stop(reason: "heartbeat \(e.status)")
                        return
                    default: break // 429 or a network blip: keep playing, try at the next beat
                    }
                } catch {
                    self.log("heartbeat failed: \(error.localizedDescription)")
                }
            }
        }
    }

    // MARK: Observation

    private func observe(_ item: AVPlayerItem) {
        observers = [
            item.observe(\.status) { [weak self] item, _ in
                Task { @MainActor in
                    guard let self else { return }
                    switch item.status {
                    case .readyToPlay:
                        self.duration = item.duration.seconds.isFinite ? item.duration.seconds : 0
                        self.log("item ready, duration \(Int(self.duration)) s")
                    case .failed:
                        self.state = "Error: \(item.error?.localizedDescription ?? "failed")"
                        self.log("item failed: \(Self.describe(item.error))")
                        self.logErrorLog(item)
                    default: break
                    }
                }
            },
            player.observe(\.timeControlStatus) { [weak self] p, _ in
                Task { @MainActor in
                    guard let self else { return }
                    self.isPlaying = p.timeControlStatus == .playing
                    if self.state.hasPrefix("Error") { return }
                    switch p.timeControlStatus {
                    case .playing: self.state = "Playing"
                    case .paused: self.state = self.player.currentItem == nil ? "Stopped" : "Paused"
                    case .waitingToPlayAtSpecifiedRate: self.state = "Buffering (\(p.reasonForWaitingToPlay?.rawValue ?? "?"))"
                    @unknown default: break
                    }
                    self.updateNowPlaying()
                }
            },
        ]
        notes = [
            NotificationCenter.default.addObserver(forName: AVPlayerItem.newErrorLogEntryNotification, object: item, queue: .main) { [weak self] _ in
                Task { @MainActor in self?.logErrorLog(item) }
            },
            NotificationCenter.default.addObserver(forName: AVPlayerItem.failedToPlayToEndTimeNotification, object: item, queue: .main) { [weak self] n in
                let err = n.userInfo?[AVPlayerItemFailedToPlayToEndTimeErrorKey] as? Error
                Task { @MainActor in self?.log("failed to play to end: \(Self.describe(err))") }
            },
            NotificationCenter.default.addObserver(forName: AVPlayerItem.didPlayToEndTimeNotification, object: item, queue: .main) { [weak self] _ in
                Task { @MainActor in
                    self?.log("played to the end")
                    self?.stop(reason: "finished")
                }
            },
        ]
        timeObserver = player.addPeriodicTimeObserver(forInterval: CMTime(seconds: 1, preferredTimescale: 10), queue: .main) { [weak self] t in
            Task { @MainActor in
                guard let self else { return }
                self.position = t.seconds
                if Date().timeIntervalSince(self.lastStatusLog) >= 10 {
                    self.lastStatusLog = Date()
                    let buffered = self.player.currentItem?.loadedTimeRanges.last.map { CMTimeRangeGetEnd($0.timeRangeValue).seconds } ?? 0
                    self.log("at \(Int(t.seconds)) s, buffered to \(Int(buffered)) s, \(self.state)")
                }
                self.updateNowPlaying()
            }
        }
    }

    private func logErrorLog(_ item: AVPlayerItem) {
        guard let ev = item.errorLog()?.events.last else { return }
        log("AVPlayer error log: \(ev.errorDomain) \(ev.errorStatusCode) \(ev.errorComment ?? "") uri=\(ev.uri ?? "-")")
    }

    nonisolated static func describe(_ error: Error?) -> String {
        guard let e = error as NSError? else { return "unknown" }
        var s = "\(e.domain) \(e.code) \(e.localizedDescription)"
        if let u = e.userInfo[NSUnderlyingErrorKey] as? NSError { s += " ← \(u.domain) \(u.code) \(u.localizedDescription)" }
        return s
    }

    private func loadTrackInfo(api: SiteAPI, id: String) async {
        guard let t = try? await api.track(id: id) else { return }
        title = "\(t.title) — \(t.artist.name)"
        nowPlaying.setTrack(title: t.title, artist: t.artist.name, artworkURL: t.artworkUrl)
    }

    private func updateNowPlaying() {
        nowPlaying.update(elapsed: player.currentTime().seconds, duration: duration, playing: isPlaying, fallbackTitle: title)
    }

    private func configureAudioSession() {
        #if os(iOS)
        do {
            try AVAudioSession.sharedInstance().setCategory(.playback, mode: .default)
            try AVAudioSession.sharedInstance().setActive(true)
        } catch {
            log("audio session: \(error.localizedDescription)")
        }
        #endif
    }
}
