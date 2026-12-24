import AVFoundation
import Combine
import Foundation

/// Plays the queue through the site's play sessions (docs/api.md, "Play sessions" and "Native
/// playback"): POST /api/play per track, heartbeats while audio plays, renewed tokens from the
/// heartbeat answers, and an end call when a track stops, is skipped or finishes.
///
/// Signed out, a track plays its public 30-second preview instead, when it has one.
@MainActor
final class PlayerModel: ObservableObject {
    @Published private(set) var queue = PlayQueue()
    @Published private(set) var isPlaying = false
    @Published private(set) var isBuffering = false
    @Published private(set) var position: Double = 0
    @Published private(set) var duration: Double = 0
    /// Whether the current track is a preview (signed out).
    @Published private(set) var isPreview = false
    @Published var message: String?

    /// How far ahead AVPlayer buffers. Left to itself it fetches a whole track at once, which
    /// trips the Worker's segment pace (a burst of 30, then a few a second).
    static let forwardBuffer: TimeInterval = 45

    private let player = AVPlayer()
    private let nowPlaying = NowPlaying()
    private let apiProvider: () -> APIClient
    private let signedIn: () -> Bool

    private var api: APIClient?
    private var grant: PlayGrant?
    private var loader: HLSResourceLoader?
    private var heartbeatTask: Task<Void, Never>?
    private var startTask: Task<Void, Never>?
    private var observers: [NSKeyValueObservation] = []
    private var itemNotes: [NSObjectProtocol] = []
    private var sessionNotes: [NSObjectProtocol] = []
    private var timeObserver: Any?

    init(api: @escaping () -> APIClient, signedIn: @escaping () -> Bool) {
        apiProvider = api
        self.signedIn = signedIn
        player.automaticallyWaitsToMinimizeStalling = true
        nowPlaying.attach(.init(
            play: { [weak self] in self?.resume() },
            pause: { [weak self] in self?.pause() },
            seek: { [weak self] in self?.seek(to: $0) },
            next: { [weak self] in self?.next() },
            previous: { [weak self] in self?.previous() }))
        observePlayer()
        observeAudioSession()
    }

    var current: Track? { queue.current }

    // MARK: Commands

    /// Plays `track`, with `context` (the release or list it was picked from) as the queue.
    func play(_ track: Track, in context: [Track]) {
        queue.replace(with: context.isEmpty ? [track] : context, startingAt: track)
        startCurrent()
    }

    func playNext(_ track: Track) {
        let wasEmpty = queue.current == nil
        queue.playNext(track)
        if wasEmpty { startCurrent() }
        updateCommands()
    }

    func addToQueue(_ track: Track) {
        let wasEmpty = queue.current == nil
        queue.append(track)
        if wasEmpty { startCurrent() }
        updateCommands()
    }

    func jump(to index: Int) {
        queue.jump(to: index)
        startCurrent()
    }

    func removeFromQueue(at index: Int) {
        let playing = queue.index == index
        queue.remove(at: index)
        if playing { if queue.current != nil { startCurrent() } else { stop() } }
        updateCommands()
    }

    func toggle() { isPlaying ? pause() : resume() }
    func resume() { if player.currentItem == nil { startCurrent() } else { player.play() } }
    func pause() { player.pause() }

    func seek(to seconds: Double) {
        position = seconds
        player.seek(to: CMTime(seconds: seconds, preferredTimescale: 1000), toleranceBefore: .zero, toleranceAfter: .zero)
    }

    func next() {
        guard queue.next() else { return }
        startCurrent()
    }

    /// Back to the start of the track after the first few seconds, else the previous track.
    func previous() {
        if position > 3 || !queue.previous() { seek(to: 0); return }
        startCurrent()
    }

    func cycleRepeat() {
        let all = PlayQueue.Repeat.allCases
        queue.repeatMode = all[(all.firstIndex(of: queue.repeatMode)! + 1) % all.count]
        updateCommands()
    }

    /// Stops and empties the queue (signing out).
    func stop() {
        teardown()
        queue.clear()
        nowPlaying.clear()
        position = 0
        duration = 0
    }

    // MARK: Starting a track

    private func startCurrent() {
        teardown()
        guard let track = queue.current else { nowPlaying.clear(); return }
        message = nil
        position = 0
        duration = track.duration
        nowPlaying.setTrack(track)
        updateCommands()
        isBuffering = true
        configureAudioSession()
        startTask = Task { [weak self] in await self?.load(track) }
    }

    private func load(_ track: Track) async {
        guard signedIn() else {
            guard let preview = track.previewUrl else {
                fail("Sign in to listen to this track.")
                return
            }
            isPreview = true
            duration = min(track.duration, 30)
            attach(AVPlayerItem(url: absoluteURL(preview) ?? preview))
            return
        }
        isPreview = false
        let api = apiProvider()
        do {
            let g = try await api.play(trackID: track.id)
            guard !Task.isCancelled, queue.current?.id == track.id else {
                try? await api.endPlay(sessionID: g.sessionId)
                return
            }
            self.api = api
            grant = g
            let token = PlayToken(token: g.token, segmentToken: g.segmentToken, expiresAt: g.expiresAt)
            let loader = HLSResourceLoader(token: token)
            loader.onFatal = { [weak self] e in
                Task { @MainActor in self?.fail(Self.advice(for: e)) }
            }
            self.loader = loader
            let asset = AVURLAsset(url: PlaylistRewriter.toCustom(g.playlistUrl))
            asset.resourceLoader.setDelegate(loader, queue: loader.queue)
            attach(AVPlayerItem(asset: asset))
            startHeartbeats(g, token: token, api: api)
        } catch is CancellationError {
        } catch let e as APIError {
            fail(Self.advice(for: e))
        } catch {
            fail(error.localizedDescription)
        }
    }

    private func attach(_ item: AVPlayerItem) {
        item.preferredForwardBufferDuration = Self.forwardBuffer
        observe(item)
        player.replaceCurrentItem(with: item)
        player.play()
    }

    /// Ends the current play session and drops the item. The queue stays.
    private func teardown() {
        startTask?.cancel()
        startTask = nil
        heartbeatTask?.cancel()
        heartbeatTask = nil
        player.pause()
        player.replaceCurrentItem(with: nil)
        observers = []
        itemNotes.forEach(NotificationCenter.default.removeObserver)
        itemNotes = []
        if let g = grant, let api {
            Task { try? await api.endPlay(sessionID: g.sessionId) }
        }
        grant = nil
        loader = nil
        api = nil
        isPlaying = false
        isBuffering = false
    }

    private func fail(_ text: String) {
        teardown()
        message = text
        nowPlaying.update(elapsed: position, duration: duration, playing: false)
    }

    static func advice(for e: APIError) -> String {
        switch e.status {
        case 401: return "Your session has ended. Sign in again."
        case 402: return "This track needs a membership."
        case 403: return e.code == "confirmation_required" ? "Confirm it is you from the email we sent, then try again." : "You do not have access to this track."
        case 404: return "This track is no longer available."
        case 429: return "Too many plays at once on this account. Stop playing elsewhere and try again."
        default: return e.message
        }
    }

    // MARK: Heartbeats

    /// Every `heartbeatSeconds`, only while audio is playing. A renewal replaces both tokens for the
    /// loader's next request.
    private func startHeartbeats(_ g: PlayGrant, token: PlayToken, api: APIClient) {
        heartbeatTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(max(g.heartbeatSeconds, 5)))
                guard let self, !Task.isCancelled, self.grant?.sessionId == g.sessionId else { return }
                guard self.player.timeControlStatus == .playing else { continue }
                let pos = self.player.currentTime().seconds
                let durations = self.loader.map { l in l.queue.sync { l.segmentDurations } } ?? []
                do {
                    let hb = try await api.heartbeat(sessionID: g.sessionId, positionMs: Int(pos * 1000),
                                                     segment: PlaylistRewriter.segmentIndex(at: pos, durations: durations))
                    token.apply(hb)
                } catch let e as APIError where [401, 403, 404, 409].contains(e.status) {
                    if e.status == 409 { self.grant = nil } // already ended
                    self.fail(Self.advice(for: e))
                    return
                } catch {
                    // A network blip or 429: keep playing and try at the next beat.
                }
            }
        }
    }

    // MARK: Observation

    private func observePlayer() {
        timeObserver = player.addPeriodicTimeObserver(forInterval: CMTime(seconds: 0.5, preferredTimescale: 10), queue: .main) { [weak self] t in
            MainActor.assumeIsolated {
                guard let self, self.player.currentItem != nil else { return }
                self.position = t.seconds
                self.nowPlaying.update(elapsed: t.seconds, duration: self.duration, playing: self.isPlaying)
            }
        }
    }

    private func observe(_ item: AVPlayerItem) {
        observers = [
            item.observe(\.status) { [weak self] item, _ in
                Task { @MainActor in
                    guard let self, self.player.currentItem === item else { return }
                    if item.status == .readyToPlay, item.duration.seconds.isFinite, item.duration.seconds > 0 {
                        self.duration = item.duration.seconds
                    } else if item.status == .failed, self.message == nil {
                        self.fail("This track could not be played. Try again in a moment.")
                    }
                }
            },
            player.observe(\.timeControlStatus) { [weak self] p, _ in
                Task { @MainActor in
                    guard let self else { return }
                    self.isPlaying = p.timeControlStatus == .playing
                    self.isBuffering = p.timeControlStatus == .waitingToPlayAtSpecifiedRate
                    self.nowPlaying.update(elapsed: self.position, duration: self.duration, playing: self.isPlaying)
                }
            },
        ]
        itemNotes = [
            NotificationCenter.default.addObserver(forName: AVPlayerItem.didPlayToEndTimeNotification, object: item, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.finished() }
            },
        ]
    }

    private func finished() {
        if queue.advanceAfterFinish() {
            startCurrent()
        } else {
            teardown()
            position = 0
            nowPlaying.update(elapsed: 0, duration: duration, playing: false)
        }
    }

    private func updateCommands() {
        var q = queue
        let hasNext = q.next()
        nowPlaying.setCommandsEnabled(next: hasNext, previous: queue.current != nil)
    }

    // MARK: Audio session

    private func configureAudioSession() {
        #if os(iOS)
        try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .default, policy: .longFormAudio)
        try? AVAudioSession.sharedInstance().setActive(true)
        #endif
    }

    private func observeAudioSession() {
        #if os(iOS)
        let c = NotificationCenter.default
        sessionNotes = [
            // After a call or another app's audio: resume when the system says so.
            c.addObserver(forName: AVAudioSession.interruptionNotification, object: nil, queue: .main) { [weak self] n in
                guard let raw = n.userInfo?[AVAudioSessionInterruptionTypeKey] as? UInt,
                      AVAudioSession.InterruptionType(rawValue: raw) == .ended,
                      let opts = n.userInfo?[AVAudioSessionInterruptionOptionKey] as? UInt,
                      AVAudioSession.InterruptionOptions(rawValue: opts).contains(.shouldResume) else { return }
                MainActor.assumeIsolated { self?.resume() }
            },
            // Headphones unplugged: pause, as other players do (AVPlayer does this itself; keep the UI in step).
            c.addObserver(forName: AVAudioSession.routeChangeNotification, object: nil, queue: .main) { [weak self] n in
                guard let raw = n.userInfo?[AVAudioSessionRouteChangeReasonKey] as? UInt,
                      AVAudioSession.RouteChangeReason(rawValue: raw) == .oldDeviceUnavailable else { return }
                MainActor.assumeIsolated { self?.pause() }
            },
        ]
        #endif
    }
}
