import Foundation
import MediaPlayer
#if os(iOS)
import UIKit
typealias PlatformImage = UIImage
#else
import AppKit
typealias PlatformImage = NSImage
#endif

/// Lock screen and Control Center: the now-playing info and the remote commands.
@MainActor
final class NowPlaying {
    private var info: [String: Any] = [:]
    private var trackTitle: String?

    func attach(play: @escaping () -> Void, pause: @escaping () -> Void, seek: @escaping (Double) -> Void, skip: @escaping () -> Void) {
        let c = MPRemoteCommandCenter.shared()
        c.playCommand.addTarget { _ in play(); return .success }
        c.pauseCommand.addTarget { _ in pause(); return .success }
        c.togglePlayPauseCommand.addTarget { _ in
            if MPNowPlayingInfoCenter.default().playbackState == .playing { pause() } else { play() }
            return .success
        }
        c.changePlaybackPositionCommand.addTarget { e in
            guard let e = e as? MPChangePlaybackPositionCommandEvent else { return .commandFailed }
            seek(e.positionTime)
            return .success
        }
        // One track only: "next" skips it, which ends the play session.
        c.nextTrackCommand.addTarget { _ in skip(); return .success }
        c.previousTrackCommand.isEnabled = false
    }

    func setTrack(title: String, artist: String, artworkURL: URL?) {
        trackTitle = title
        info[MPMediaItemPropertyTitle] = title
        info[MPMediaItemPropertyArtist] = artist
        MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        guard let artworkURL else { return }
        Task {
            guard let (data, _) = try? await URLSession.shared.data(from: artworkURL),
                  let image = PlatformImage(data: data) else { return }
            let art = MPMediaItemArtwork(boundsSize: image.size) { _ in image }
            info[MPMediaItemPropertyArtwork] = art
            MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        }
    }

    func update(elapsed: Double, duration: Double, playing: Bool, fallbackTitle: String) {
        if trackTitle == nil { info[MPMediaItemPropertyTitle] = fallbackTitle.isEmpty ? "Playback test" : fallbackTitle }
        if elapsed.isFinite { info[MPNowPlayingInfoPropertyElapsedPlaybackTime] = elapsed }
        if duration > 0 { info[MPMediaItemPropertyPlaybackDuration] = duration }
        info[MPNowPlayingInfoPropertyPlaybackRate] = playing ? 1.0 : 0.0
        MPNowPlayingInfoCenter.default().nowPlayingInfo = info
        MPNowPlayingInfoCenter.default().playbackState = playing ? .playing : .paused
    }

    func clear() {
        info = [:]
        trackTitle = nil
        MPNowPlayingInfoCenter.default().nowPlayingInfo = nil
        MPNowPlayingInfoCenter.default().playbackState = .stopped
    }
}
