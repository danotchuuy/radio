import Foundation

// The shapes of docs/api.md. Only the fields the app uses are decoded; unknown ones are ignored.

struct Site: Decodable, Equatable {
    var name: String
    var tagline: String
    var baseUrl: String
    var accentColor: String
    var signInMethods: [String]
    var minimumAge: Int
}

struct Me: Decodable, Equatable {
    var user: User?
}

struct User: Decodable, Equatable, Identifiable {
    var id: String
    var email: String
    var displayName: String
    var artistId: String?
    var membership: Membership?
    var freshUntil: Date?
}

struct Membership: Decodable, Equatable {
    var status: String
    var active: Bool
    var currentPeriodEnd: Date?
    var cancelAtPeriodEnd: Bool
}

struct ArtistCard: Decodable, Hashable, Identifiable {
    var id: String
    var slug: String
    var name: String
    var imageUrl: URL?
}

struct ArtistPage: Decodable, Equatable {
    var id: String
    var slug: String
    var name: String
    var imageUrl: URL?
    var imageColor: String?
    var bio: String
    var releases: [Release]
    var tracks: [Track]
}

struct Release: Decodable, Hashable, Identifiable {
    var id: String
    var artist: ArtistCard
    var title: String
    var kind: String
    var artworkUrl: URL?
    var artworkColor: String?
    var releaseDate: String?
    var tracks: [Track]

    var kindLabel: String {
        switch kind {
        case "album": return "Album"
        case "ep": return "EP"
        default: return "Single"
        }
    }

    /// The year of the release date ("2026-03-01" → "2026").
    var year: String? { releaseDate.map { String($0.prefix(4)) } }
}

struct Track: Decodable, Hashable, Identifiable {
    var id: String
    var artist: ArtistCard
    var releaseId: String?
    var title: String
    var position: Int
    var durationMs: Int
    var status: String
    var previewUrl: URL?
    var artworkUrl: URL?
    var artworkColor: String?
    /// Optional so a missing flag does not hide the whole list; read `lyricsAvailable`.
    var hasLyrics: Bool?

    var lyricsAvailable: Bool { hasLyrics ?? false }
    var duration: TimeInterval { TimeInterval(durationMs) / 1000 }
    var isLive: Bool { status == "live" }
}

struct GenreCount: Decodable, Hashable, Identifiable {
    var id: String
    var name: String
    var releases: Int
}

struct SearchResults: Decodable, Equatable {
    var artists: [ArtistCard]
    var releases: [Release]
    var tracks: [Track]

    var isEmpty: Bool { artists.isEmpty && releases.isEmpty && tracks.isEmpty }
}

struct Page<T: Decodable>: Decodable {
    var items: [T]
    var next: String?
}

struct Items<T: Decodable>: Decodable {
    var items: [T]
}

struct PlayGrant: Decodable {
    var sessionId: String
    var playlistUrl: URL
    var token: String
    /// For segment URLs' `?st=` only; never sent as a bearer token.
    var segmentToken: String?
    var expiresAt: Date
    var heartbeatSeconds: Int
}

struct HeartbeatResponse: Decodable, Equatable {
    var token: String?
    var segmentToken: String?
    var expiresAt: Date?
}

/// A finished sign-in: the session token the app keeps in the keychain.
struct AppSession: Decodable {
    var sessionToken: String
    var me: Me
}

/// A new account waiting for its address to be confirmed (native Sign in with Apple).
struct PendingSignup: Decodable, Equatable {
    var provider: String
    var email: String
    var name: String
    var ticket: String
}

enum JSON {
    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { dec in
            let s = try dec.singleValueContainer().decode(String.self)
            if let date = parseDate(s) { return date }
            throw DecodingError.dataCorrupted(.init(codingPath: dec.codingPath, debugDescription: "bad date \(s)"))
        }
        return d
    }()

    static func parseDate(_ s: String) -> Date? {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = f.date(from: s) { return d }
        f.formatOptions = [.withInternetDateTime]
        return f.date(from: s)
    }
}

/// Formats seconds as m:ss.
func formatTime(_ seconds: TimeInterval) -> String {
    guard seconds.isFinite, seconds >= 0 else { return "0:00" }
    let s = Int(seconds.rounded(.down))
    return String(format: "%d:%02d", s / 60, s % 60)
}
