import SwiftUI

/// The bar above the tabs: artwork, title, play/pause and next. Tapping opens the full player.
struct MiniPlayer: View {
    @EnvironmentObject private var player: PlayerModel
    let open: () -> Void

    var body: some View {
        if let t = player.current {
            HStack(spacing: 12) {
                Artwork(url: t.artworkUrl, color: t.artworkColor, corner: 6).frame(width: 44)
                VStack(alignment: .leading, spacing: 2) {
                    Text(t.title).font(.subheadline.weight(.medium)).lineLimit(1)
                    Text(player.message ?? t.artist.name)
                        .font(.caption)
                        .foregroundStyle(player.message == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(.red))
                        .lineLimit(1)
                }
                Spacer()
                PlayPauseButton(size: .title2)
                Button { player.next() } label: { Image(systemName: "forward.fill").font(.title3) }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Next")
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 14, style: .continuous))
            .overlay(alignment: .bottom) {
                GeometryReader { g in
                    Rectangle().fill(.tint)
                        .frame(width: g.size.width * progress, height: 2)
                }
                .frame(height: 2)
                .padding(.horizontal, 12)
            }
            .padding(.horizontal, 8)
            .padding(.bottom, 4)
            .contentShape(Rectangle())
            .onTapGesture(perform: open)
            .accessibilityAction(named: "Open player", open)
        }
    }

    private var progress: CGFloat {
        player.duration > 0 ? CGFloat(min(max(player.position / player.duration, 0), 1)) : 0
    }
}

struct PlayPauseButton: View {
    @EnvironmentObject private var player: PlayerModel
    var size: Font = .largeTitle

    var body: some View {
        Button { player.toggle() } label: {
            ZStack {
                Image(systemName: player.isPlaying ? "pause.fill" : "play.fill")
                    .opacity(player.isBuffering ? 0 : 1)
                if player.isBuffering { ProgressView() }
            }
            .font(size)
            .frame(minWidth: 32, minHeight: 32)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(player.isPlaying ? "Pause" : "Play")
    }
}

/// The full player: artwork, scrubber, controls, and the queue below.
struct NowPlayingView: View {
    @EnvironmentObject private var player: PlayerModel
    @Environment(\.dismiss) private var dismiss
    @State private var scrubbing: Double?

    var body: some View {
        NavigationStack {
            ZStack {
                (Color(hex: player.current?.artworkColor) ?? .gray).opacity(0.35).ignoresSafeArea()
                List {
                    Section {
                        header
                            .listRowBackground(Color.clear)
                            .listRowSeparator(.hidden)
                    }
                    queueSection
                }
                .scrollContentBackground(.hidden)
            }
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button { dismiss() } label: { Image(systemName: "chevron.down") }
                        .accessibilityLabel("Close player")
                }
            }
        }
    }

    @ViewBuilder
    private var header: some View {
        if let t = player.current {
            VStack(spacing: 16) {
                Artwork(url: t.artworkUrl, color: t.artworkColor, corner: 14)
                    .frame(maxWidth: 340)
                    .shadow(radius: 20, y: 10)
                    .scaleEffect(player.isPlaying ? 1 : 0.92)
                    .animation(.spring(duration: 0.4), value: player.isPlaying)
                VStack(spacing: 4) {
                    Text(t.title).font(.title2.bold()).multilineTextAlignment(.center)
                    Text(t.artist.name).font(.title3).foregroundStyle(.secondary)
                    if player.isPreview {
                        Text("Preview · sign in for the full track").font(.caption).foregroundStyle(.secondary)
                    }
                    if let m = player.message {
                        Text(m).font(.callout).foregroundStyle(.red).multilineTextAlignment(.center)
                    }
                }
                VStack(spacing: 2) {
                    Slider(value: Binding(get: { scrubbing ?? player.position },
                                          set: { scrubbing = $0 }),
                           in: 0...max(player.duration, 1)) { editing in
                        if !editing, let s = scrubbing { player.seek(to: s); scrubbing = nil }
                    }
                    HStack {
                        Text(formatTime(scrubbing ?? player.position))
                        Spacer()
                        Text("-" + formatTime(max(player.duration - (scrubbing ?? player.position), 0)))
                    }
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                }
                HStack(spacing: 40) {
                    Button { player.previous() } label: { Image(systemName: "backward.fill") }
                        .accessibilityLabel("Previous")
                    PlayPauseButton(size: .system(size: 44))
                    Button { player.next() } label: { Image(systemName: "forward.fill") }
                        .accessibilityLabel("Next")
                }
                .font(.title)
                .buttonStyle(.plain)
                HStack {
                    Spacer()
                    Button { player.cycleRepeat() } label: {
                        Image(systemName: player.queue.repeatMode == .one ? "repeat.1" : "repeat")
                            .foregroundStyle(player.queue.repeatMode == .off ? AnyShapeStyle(.secondary) : AnyShapeStyle(.tint))
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Repeat: \(player.queue.repeatMode.rawValue)")
                }
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 8)
        } else {
            ContentUnavailableView("Nothing playing", systemImage: "music.note")
        }
    }

    @ViewBuilder
    private var queueSection: some View {
        let q = player.queue
        if let i = q.index, i + 1 < q.tracks.count {
            Section("Up Next") {
                ForEach(Array(q.tracks.enumerated()).dropFirst(i + 1), id: \.offset) { pair in
                    Button { player.jump(to: pair.offset) } label: {
                        HStack(spacing: 12) {
                            Artwork(url: pair.element.artworkUrl, color: pair.element.artworkColor, corner: 4).frame(width: 40)
                            VStack(alignment: .leading) {
                                Text(pair.element.title).lineLimit(1)
                                Text(pair.element.artist.name).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                            }
                            Spacer()
                            Text(formatTime(pair.element.duration)).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                        }
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .listRowBackground(Color.clear)
                    .swipeActions {
                        Button(role: .destructive) { player.removeFromQueue(at: pair.offset) } label: {
                            Label("Remove", systemImage: "trash")
                        }
                    }
                }
            }
        }
    }
}
