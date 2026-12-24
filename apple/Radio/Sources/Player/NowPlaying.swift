import Foundation
import MediaPlayer
#if os(iOS)
import UIKit
typealias PlatformImage = UIImage
#else
import AppKit
typealias PlatformImage = NSImage
#endif

/// Lock screen, Control Center and the Mac's Now Playing: the track info and the remote commands.
@MainActor
final class NowPlaying {
    private var info: [String: Any] = [:]
    private var artworkTask: Task<Void, Never>?

    struct Commands {
        var play: () -> Void
        var pause: () -> Void
        var seek: (Double) -> Void
        var next: () -> Void
        var previous: () -> Void
    }

    func attach(_ c: Commands) {
        let cc = MPRemoteCommandCenter.shared()
        cc.playCommand.addTarget { _ in c.play(); return .success }
        cc.pauseCommand.addTarget { _ in c.pause(); return .success }
        cc.togglePlayPauseCommand.addTarget { _ in
            if MPNowPlayingInfoCenter.default().playbackState == .playing { c.pause() } else { c.play() }
            return .success
        }
        cc.changePlaybackPositionCommand.addTarget { e in
            guard let e = e as? MPChangePlaybackPositionCommandEvent else { return .commandFailed }
            c.seek(e.positionTime)
            return .success
        }
        cc.nextTrackCommand.addTarget { _ in c.next(); return .success }
        cc.previousTrackCommand.addTarget { _ in c.previous(); return .success }
    }

    func setCommandsEnabled(next: Bool, previous: Bool) {
        MPRemoteCommandCenter.shared().nextTrackCommand.isEnabled = next
        MPRemoteCommandCenter.shared().previousTrackCommand.isEnabled = previous
    }

    func setTrack(_ t: Track) {
        artworkTask?.cancel()
        info = [MPMediaItemPropertyTitle: t.title,
                MPMediaItemPropertyArtist: t.artist.name,
                MPMediaItemPropertyPlaybackDuration: t.duration,
                MPNowPlayingInfoPropertyElapsedPlaybackTime: 0.0,
                MPNowPlayingInfoPropertyPlaybackRate: 0.0]
        MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        guard let url = absoluteURL(t.artworkUrl) else { return }
        artworkTask = Task {
            guard let (data, _) = try? await URLSession.shared.data(from: url), !Task.isCancelled,
                  let image = PlatformImage(data: data) else { return }
            info[MPMediaItemPropertyArtwork] = MPMediaItemArtwork(boundsSize: image.size) { _ in image }
            MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        }
    }

    func update(elapsed: Double, duration: Double, playing: Bool) {
        if elapsed.isFinite { info[MPNowPlayingInfoPropertyElapsedPlaybackTime] = elapsed }
        if duration > 0 { info[MPMediaItemPropertyPlaybackDuration] = duration }
        info[MPNowPlayingInfoPropertyPlaybackRate] = playing ? 1.0 : 0.0
        MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        MPNowPlayingInfoCenter.default().playbackState = playing ? .playing : .paused
    }

    func clear() {
        artworkTask?.cancel()
        info = [:]
        MPNowPlayingInfoCenter.default().nowPlayingInfo = nil
        MPNowPlayingInfoCenter.default().playbackState = .stopped
    }
}
