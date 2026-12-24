import SwiftUI

@main
struct RadioPlaybackTestApp: App {
    @StateObject private var player = PlaybackController()

    var body: some Scene {
        WindowGroup {
            ContentView()
                .environmentObject(player)
        }
    }
}

/// Settings are kept in UserDefaults. Launch arguments override them (`-trackID abc`), which is
/// how the simulator runs are driven: `-autoplay YES` starts at launch, `-seekAfter 20 -seekTo 50`
/// seeks once, and `-stopAfter 90` stops and ends the session.
struct ContentView: View {
    @EnvironmentObject private var player: PlaybackController
    @AppStorage("baseURL") private var baseURL = "https://radio-test.example.com"
    @AppStorage("sessionToken") private var sessionToken = ""
    @AppStorage("trackID") private var trackID = ""
    @AppStorage("segmentMode") private var mode: SegmentMode = .redirectQuery
    @AppStorage("direct") private var direct = false
    @AppStorage("directPlaylist") private var directPlaylist = "http://127.0.0.1:8765/hls/test/index.m3u8"
    @AppStorage("directToken") private var directToken = ""
    @AppStorage("directSegmentToken") private var directSegmentToken = "S"
    @State private var autoStarted = false

    private var settings: PlaybackSettings {
        PlaybackSettings(baseURL: baseURL, sessionToken: sessionToken, trackID: trackID, mode: mode,
                         direct: direct, directPlaylist: directPlaylist, directToken: directToken,
                         directSegmentToken: directSegmentToken)
    }

    var body: some View {
        NavigationStack {
            Form {
                Section("Site") {
                    TextField("Base URL", text: $baseURL).autocorrectionDisabled()
                    SecureField("Session token", text: $sessionToken)
                    TextField("Track ID", text: $trackID).autocorrectionDisabled()
                }
                Section("Test") {
                    Picker("Segments", selection: $mode) {
                        ForEach(SegmentMode.allCases) { Text($0.rawValue).tag($0) }
                    }
                    Toggle("Direct stream (no site)", isOn: $direct)
                    if direct {
                        TextField("Playlist URL", text: $directPlaylist).autocorrectionDisabled()
                        TextField("Play token", text: $directToken).autocorrectionDisabled()
                        TextField("Segment token (separate from the play token)", text: $directSegmentToken).autocorrectionDisabled()
                    }
                }
                Section("Player") {
                    Text(player.title.isEmpty ? "Nothing playing" : player.title)
                    Text(player.state).font(.callout).foregroundStyle(.secondary)
                    HStack {
                        Text(time(player.position)).monospacedDigit()
                        Slider(value: Binding(get: { player.position }, set: { player.seek(to: $0) }),
                               in: 0...max(player.duration, 1))
                        Text(time(player.duration)).monospacedDigit()
                    }
                    HStack {
                        Button("Play") { Task { await player.start(settings) } }
                        Spacer()
                        Button(player.isPlaying ? "Pause" : "Resume") { player.isPlaying ? player.pause() : player.resume() }
                        Spacer()
                        Button("Stop") { player.stop(reason: "stopped") }
                    }
                    .buttonStyle(.borderless)
                    Text("Token renewals: \(player.renewals)").font(.caption)
                }
                Section("Log") {
                    ForEach(Array(player.lines.suffix(60).enumerated().reversed()), id: \.offset) { _, line in
                        Text(line).font(.caption.monospaced())
                    }
                }
            }
            .navigationTitle("Playback test")
        }
        .task { await autoRun() }
    }

    private func autoRun() async {
        let d = UserDefaults.standard
        guard d.bool(forKey: "autoplay"), !autoStarted else { return }
        autoStarted = true
        await player.start(settings)
        let seekAfter = d.double(forKey: "seekAfter"), seekTo = d.double(forKey: "seekTo")
        let stopAfter = d.double(forKey: "stopAfter")
        if seekAfter > 0 {
            try? await Task.sleep(for: .seconds(seekAfter))
            player.seek(to: seekTo)
        }
        if stopAfter > 0 {
            try? await Task.sleep(for: .seconds(max(0, stopAfter - seekAfter)))
            player.stop(reason: "stopped (stopAfter)")
        }
    }

    private func time(_ s: Double) -> String {
        guard s.isFinite, s >= 0 else { return "0:00" }
        return String(format: "%d:%02d", Int(s) / 60, Int(s) % 60)
    }
}
