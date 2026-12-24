import SwiftUI

/// New releases, filtered by genre.
struct BrowseView: View {
    @EnvironmentObject private var session: SessionModel
    @State private var genres: [GenreCount] = []
    @State private var genre: String?
    @State private var releases: [Release]?
    @State private var error: String?

    private let columns = [GridItem(.adaptive(minimum: 150), spacing: 16)]

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                if !genres.isEmpty { genreChips }
                if let releases {
                    if releases.isEmpty {
                        ContentUnavailableView("Nothing here yet", systemImage: "music.note.list",
                                               description: Text(genre == nil ? "New releases will show up here." : "No releases in this genre yet."))
                    } else {
                        LazyVGrid(columns: columns, alignment: .leading, spacing: 20) {
                            ForEach(releases) { r in
                                NavigationLink(value: Route.release(r.id)) { ReleaseTile(release: r) }
                                    .buttonStyle(.plain)
                            }
                        }
                        .padding(.horizontal)
                    }
                } else if let error {
                    ContentUnavailableView {
                        Label("Could not load", systemImage: "wifi.exclamationmark")
                    } description: { Text(error) } actions: {
                        Button("Try Again") { Task { await load() } }
                    }
                } else {
                    ProgressView().frame(maxWidth: .infinity).padding(.top, 80)
                }
            }
            .padding(.vertical)
        }
        .navigationTitle(session.siteName.isEmpty ? "Browse" : session.siteName)
        .refreshable { await load() }
        .task(id: genre) { await load() }
        .task { genres = ((try? await session.api.genres()) ?? []).filter { $0.releases > 0 } }
        .routes()
    }

    private var genreChips: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 8) {
                chip("All", selected: genre == nil) { genre = nil }
                ForEach(genres) { g in
                    chip(g.name, selected: genre == g.id) { genre = g.id }
                }
            }
            .padding(.horizontal)
        }
    }

    private func chip(_ title: String, selected: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title)
                .font(.subheadline.weight(.medium))
                .padding(.horizontal, 14)
                .padding(.vertical, 7)
                .background(selected ? AnyShapeStyle(.tint) : AnyShapeStyle(.quaternary), in: Capsule())
                .foregroundStyle(selected ? .white : .primary)
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private func load() async {
        error = nil
        do { releases = try await session.api.recentReleases(genre: genre) } catch is CancellationError {} catch {
            if (error as? URLError)?.code == .cancelled { return }
            if releases == nil { self.error = error.localizedDescription }
        }
    }
}

/// Artists, releases and tracks matching what is typed.
struct SearchView: View {
    @EnvironmentObject private var session: SessionModel
    @State private var query = ""
    @State private var results: SearchResults?
    @State private var searching = false

    var body: some View {
        List {
            if let r = results {
                if r.isEmpty {
                    ContentUnavailableView.search(text: query)
                }
                if !r.artists.isEmpty {
                    Section("Artists") {
                        ForEach(r.artists) { a in
                            NavigationLink(value: Route.artist(a.slug)) {
                                HStack(spacing: 12) {
                                    ArtistImage(artist: a).frame(width: 44)
                                    Text(a.name)
                                }
                            }
                        }
                    }
                }
                if !r.releases.isEmpty {
                    Section("Releases") {
                        ForEach(r.releases) { rel in
                            NavigationLink(value: Route.release(rel.id)) {
                                HStack(spacing: 12) {
                                    Artwork(url: rel.artworkUrl, color: rel.artworkColor, corner: 4).frame(width: 44)
                                    VStack(alignment: .leading) {
                                        Text(rel.title).lineLimit(1)
                                        Text("\(rel.kindLabel) · \(rel.artist.name)").font(.caption).foregroundStyle(.secondary)
                                    }
                                }
                            }
                        }
                    }
                }
                if !r.tracks.isEmpty {
                    Section("Tracks") {
                        ForEach(r.tracks) { t in TrackRow(track: t, context: r.tracks) }
                    }
                }
            } else if query.isEmpty {
                ContentUnavailableView("Search", systemImage: "magnifyingglass",
                                       description: Text("Find artists, releases and tracks."))
            }
        }
        .overlay { if searching && results == nil { ProgressView() } }
        .navigationTitle("Search")
        .searchable(text: $query, prompt: "Artists, releases, tracks")
        .task(id: query) {
            let q = query.trimmingCharacters(in: .whitespaces)
            guard q.count >= 2 else { results = nil; return }
            try? await Task.sleep(for: .milliseconds(250)) // wait for typing to pause
            guard !Task.isCancelled else { return }
            searching = true
            defer { searching = false }
            if let r = try? await session.api.search(q), !Task.isCancelled { results = r }
        }
        .routes()
    }
}
