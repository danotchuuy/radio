import SwiftUI

extension Color {
    /// `#rrggbb` (the site's accent colour, artwork colours); nil for anything else.
    init?(hex: String?) {
        guard let hex, hex.count == 7, hex.first == "#", let v = UInt32(hex.dropFirst(), radix: 16) else { return nil }
        self.init(red: Double((v >> 16) & 0xff) / 255, green: Double((v >> 8) & 0xff) / 255, blue: Double(v & 0xff) / 255)
    }
}

/// Square artwork with the artwork colour behind it while it loads, and a note when there is none.
struct Artwork: View {
    let url: URL?
    var color: String?
    var corner: CGFloat = 8

    var body: some View {
        let bg = Color(hex: color) ?? Color.gray.opacity(0.25)
        AsyncImage(url: absoluteURL(url), transaction: Transaction(animation: .easeOut(duration: 0.2))) { phase in
            if let image = phase.image {
                image.resizable().scaledToFill()
            } else {
                ZStack {
                    bg
                    if url == nil || phase.error != nil {
                        Image(systemName: "music.note").font(.title).foregroundStyle(.secondary)
                    }
                }
            }
        }
        .aspectRatio(1, contentMode: .fit)
        .clipShape(RoundedRectangle(cornerRadius: corner, style: .continuous))
        .accessibilityHidden(true)
    }
}

/// A round artist photo.
struct ArtistImage: View {
    let artist: ArtistCard
    var color: String?

    var body: some View {
        AsyncImage(url: absoluteURL(artist.imageUrl)) { phase in
            if let image = phase.image {
                image.resizable().scaledToFill()
            } else {
                ZStack {
                    Color(hex: color) ?? Color.gray.opacity(0.25)
                    Text(String(artist.name.prefix(1))).font(.title.bold()).foregroundStyle(.secondary)
                }
            }
        }
        .aspectRatio(1, contentMode: .fit)
        .clipShape(Circle())
        .accessibilityHidden(true)
    }
}

/// A release in a grid: artwork, title, artist.
struct ReleaseTile: View {
    let release: Release
    var showArtist = true

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Artwork(url: release.artworkUrl, color: release.artworkColor)
            Text(release.title).font(.subheadline.weight(.medium)).lineLimit(1)
            Text(showArtist ? release.artist.name : [release.kindLabel, release.year].compactMap { $0 }.joined(separator: " · "))
                .font(.caption).foregroundStyle(.secondary).lineLimit(1)
        }
        .accessibilityElement(children: .combine)
    }
}

/// One track in a list. Tapping plays it with `context` as the queue.
struct TrackRow: View {
    @EnvironmentObject private var player: PlayerModel
    let track: Track
    let context: [Track]
    /// Show the position number instead of artwork (a release's track list).
    var numbered = false

    var body: some View {
        let isCurrent = player.current?.id == track.id
        Button {
            player.play(track, in: context)
        } label: {
            HStack(spacing: 12) {
                if numbered {
                    Group {
                        if isCurrent {
                            Image(systemName: player.isPlaying ? "speaker.wave.2.fill" : "speaker.fill")
                                .foregroundStyle(.tint)
                        } else {
                            Text("\(track.position)").foregroundStyle(.secondary)
                        }
                    }
                    .font(.subheadline.monospacedDigit())
                    .frame(width: 24)
                } else {
                    Artwork(url: track.artworkUrl, color: track.artworkColor, corner: 4).frame(width: 44)
                }
                VStack(alignment: .leading, spacing: 2) {
                    Text(track.title).foregroundStyle(isCurrent ? AnyShapeStyle(.tint) : AnyShapeStyle(.primary)).lineLimit(1)
                    if !numbered {
                        Text(track.artist.name).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer()
                Text(formatTime(track.duration)).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .disabled(!track.isLive)
        .contextMenu {
            Button { player.playNext(track) } label: { Label("Play Next", systemImage: "text.insert") }
            Button { player.addToQueue(track) } label: { Label("Add to Queue", systemImage: "text.append") }
            NavigationLink(value: Route.artist(track.artist.slug)) { Label("Go to Artist", systemImage: "person") }
            if let r = track.releaseId {
                NavigationLink(value: Route.release(r)) { Label("Go to Release", systemImage: "square.stack") }
            }
        }
    }
}

/// Where a navigation link goes.
enum Route: Hashable {
    case artist(String)  // slug
    case release(String) // id
}

extension View {
    /// The destinations every tab's stack can open.
    func routes() -> some View {
        navigationDestination(for: Route.self) { r in
            switch r {
            case .artist(let slug): ArtistView(slug: slug)
            case .release(let id): ReleaseView(id: id)
            }
        }
    }
}

/// Loads something once, with retry on failure.
struct Loader<T, Content: View>: View {
    let load: () async throws -> T
    @ViewBuilder let content: (T) -> Content
    @State private var value: T?
    @State private var error: String?

    var body: some View {
        Group {
            if let value {
                content(value)
            } else if let error {
                ContentUnavailableView {
                    Label("Could not load", systemImage: "wifi.exclamationmark")
                } description: {
                    Text(error)
                } actions: {
                    Button("Try Again") { self.error = nil; Task { await run() } }
                }
            } else {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task { if value == nil { await run() } }
    }

    private func run() async {
        do { value = try await load() } catch is CancellationError {} catch {
            if (error as? URLError)?.code == .cancelled { return }
            self.error = error.localizedDescription
        }
    }
}
