import SwiftUI

struct ArtistView: View {
    @EnvironmentObject private var session: SessionModel
    let slug: String

    var body: some View {
        Loader(load: { try await session.api.artist(slug: slug) }) { a in
            ArtistContent(artist: a)
        }
        #if os(iOS)
        .navigationBarTitleDisplayMode(.inline)
        #endif
    }
}

private struct ArtistContent: View {
    let artist: ArtistPage
    @State private var bioExpanded = false
    private let columns = [GridItem(.adaptive(minimum: 150), spacing: 16)]

    var card: ArtistCard { ArtistCard(id: artist.id, slug: artist.slug, name: artist.name, imageUrl: artist.imageUrl) }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                VStack(spacing: 12) {
                    ArtistImage(artist: card, color: artist.imageColor).frame(width: 160)
                    Text(artist.name).font(.largeTitle.bold()).multilineTextAlignment(.center)
                }
                .frame(maxWidth: .infinity)
                .padding(.top)
                .background(alignment: .top) {
                    LinearGradient(colors: [(Color(hex: artist.imageColor) ?? .clear).opacity(0.5), .clear],
                                   startPoint: .top, endPoint: .bottom)
                        .frame(height: 320)
                        .padding(.top, -200)
                        .ignoresSafeArea()
                }

                if !artist.bio.isEmpty {
                    VStack(alignment: .leading, spacing: 4) {
                        Text(artist.bio).lineLimit(bioExpanded ? nil : 3)
                        Button(bioExpanded ? "Less" : "More") { bioExpanded.toggle() }.font(.subheadline)
                    }
                    .padding(.horizontal)
                }

                let playable = artist.releases.flatMap(\.tracks).filter(\.isLive) + artist.tracks.filter(\.isLive)
                if !artist.releases.isEmpty {
                    Text("Releases").font(.title2.bold()).padding(.horizontal)
                    LazyVGrid(columns: columns, alignment: .leading, spacing: 20) {
                        ForEach(artist.releases) { r in
                            NavigationLink(value: Route.release(r.id)) { ReleaseTile(release: r, showArtist: false) }
                                .buttonStyle(.plain)
                        }
                    }
                    .padding(.horizontal)
                }
                if !artist.tracks.isEmpty {
                    Text("Tracks").font(.title2.bold()).padding(.horizontal)
                    LazyVStack(spacing: 10) {
                        ForEach(artist.tracks) { t in TrackRow(track: t, context: artist.tracks) }
                    }
                    .padding(.horizontal)
                }
                if playable.isEmpty && artist.releases.isEmpty {
                    ContentUnavailableView("No music yet", systemImage: "music.note")
                }
            }
            .padding(.bottom)
        }
        .navigationTitle(artist.name)
    }
}

struct ReleaseView: View {
    @EnvironmentObject private var session: SessionModel
    let id: String

    var body: some View {
        Loader(load: { try await session.api.release(id: id) }) { r in
            ReleaseContent(release: r)
        }
        #if os(iOS)
        .navigationBarTitleDisplayMode(.inline)
        #endif
    }
}

private struct ReleaseContent: View {
    @EnvironmentObject private var player: PlayerModel
    let release: Release

    var tracks: [Track] { release.tracks.filter(\.isLive) }

    var body: some View {
        List {
            Section {
                VStack(spacing: 12) {
                    Artwork(url: release.artworkUrl, color: release.artworkColor, corner: 12)
                        .frame(maxWidth: 280)
                        .shadow(color: (Color(hex: release.artworkColor) ?? .black).opacity(0.35), radius: 16, y: 8)
                    Text(release.title).font(.title2.bold()).multilineTextAlignment(.center)
                    NavigationLink(value: Route.artist(release.artist.slug)) {
                        Text(release.artist.name).font(.headline).foregroundStyle(.tint)
                    }
                    .buttonStyle(.plain)
                    Text(summary).font(.caption).foregroundStyle(.secondary)
                    HStack(spacing: 12) {
                        Button {
                            if let first = tracks.first { player.play(first, in: tracks) }
                        } label: {
                            Label("Play", systemImage: "play.fill").frame(maxWidth: .infinity)
                        }
                        .buttonStyle(.borderedProminent)
                        Button {
                            let shuffled = tracks.shuffled()
                            if let first = shuffled.first { player.play(first, in: shuffled) }
                        } label: {
                            Label("Shuffle", systemImage: "shuffle").frame(maxWidth: .infinity)
                        }
                        .buttonStyle(.bordered)
                    }
                    .controlSize(.large)
                    .disabled(tracks.isEmpty)
                }
                .frame(maxWidth: .infinity)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
            }
            Section {
                ForEach(release.tracks) { t in TrackRow(track: t, context: tracks, numbered: true) }
            }
        }
        .navigationTitle(release.title)
    }

    private var summary: String {
        let total = release.tracks.reduce(0) { $0 + $1.durationMs } / 60000
        let count = release.tracks.count == 1 ? "1 track" : "\(release.tracks.count) tracks"
        return [release.kindLabel, release.year, count, total > 0 ? "\(total) min" : nil].compactMap { $0 }.joined(separator: " · ")
    }
}
