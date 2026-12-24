import Foundation

/// How media segment URIs are written into the media playlist AVPlayer sees.
enum SegmentMode: String, CaseIterable, Identifiable, Codable {
    /// Segments use the custom scheme, so the resource loader would have to serve their bytes.
    case loader
    /// Segments use the custom scheme; the loader answers with a redirect to the real https URL
    /// (with the bearer header on the redirect request, to see whether AVFoundation keeps it).
    case redirect
    /// Segments use the custom scheme; the loader answers with a redirect to the real https URL
    /// carrying the token current at that moment in the query. Renewed tokens reach every later
    /// segment, so no long-lived segment token is needed.
    case redirectQuery
    /// Segments stay https, with the segment token in the query. The playlist and the key still
    /// go through the loader with the bearer token.
    case query

    var id: String { rawValue }
}

/// Rewrites HLS playlists so the resource loader sees the playlist and key requests.
///
/// AVPlayer calls an `AVAssetResourceLoaderDelegate` only for URLs whose scheme it cannot load
/// itself, so the playlist URL is moved to a custom scheme. The real scheme is kept in the custom
/// one: `rhlss://` stands for `https://` and `rhls://` for `http://` (the local test server).
enum PlaylistRewriter {
    static let secureScheme = "rhlss"
    static let plainScheme = "rhls"
    /// The query parameter that carries the segment token in `.query` mode.
    static let segmentTokenParameter = "st"

    static func isCustom(_ url: URL) -> Bool {
        url.scheme == secureScheme || url.scheme == plainScheme
    }

    /// `https://cdn/x` → `rhlss://cdn/x`. Other URLs are returned unchanged.
    static func toCustom(_ url: URL) -> URL {
        guard var c = URLComponents(url: url, resolvingAgainstBaseURL: true) else { return url }
        switch c.scheme {
        case "https": c.scheme = secureScheme
        case "http": c.scheme = plainScheme
        default: return url
        }
        return c.url ?? url
    }

    /// `rhlss://cdn/x` → `https://cdn/x`; nil for any other scheme.
    static func toNetwork(_ url: URL) -> URL? {
        guard var c = URLComponents(url: url, resolvingAgainstBaseURL: true) else { return nil }
        switch c.scheme {
        case secureScheme: c.scheme = "https"
        case plainScheme: c.scheme = "http"
        default: return nil
        }
        return c.url
    }

    struct Result: Equatable {
        var text: String
        /// Whether the playlist is a master (multivariant) playlist.
        var isMaster: Bool
        /// The duration of each media segment, in playlist order (empty for a master playlist).
        var segmentDurations: [Double]
    }

    /// Rewrites one playlist fetched from `base` (its real network URL).
    ///
    /// - Variant playlists, renditions and keys always move to the custom scheme.
    /// - Media segments follow `mode`. In `.query` mode they become absolute network URLs with
    ///   `segmentToken` in the query.
    static func rewrite(_ playlist: String, base: URL, mode: SegmentMode, segmentToken: String?) -> Result {
        var out: [String] = []
        var durations: [Double] = []
        let isMaster = playlist.contains("#EXT-X-STREAM-INF")
        var lines = playlist.components(separatedBy: "\n")
        if lines.last == "" { lines.removeLast() }

        for raw in lines {
            let line = raw.trimmingCharacters(in: CharacterSet(charactersIn: "\r"))
            if line.hasPrefix("#") {
                if line.hasPrefix("#EXT-X-KEY:") || line.hasPrefix("#EXT-X-SESSION-KEY:")
                    || line.hasPrefix("#EXT-X-MEDIA:") || line.hasPrefix("#EXT-X-I-FRAME-STREAM-INF:") {
                    out.append(replacingURIAttribute(line, base: base) { toCustom($0) })
                } else if line.hasPrefix("#EXT-X-MAP:") {
                    out.append(replacingURIAttribute(line, base: base) { segmentURL($0, mode: mode, token: segmentToken) })
                } else {
                    if line.hasPrefix("#EXTINF:") {
                        let value = line.dropFirst("#EXTINF:".count).split(separator: ",", maxSplits: 1).first ?? ""
                        durations.append(Double(value.trimmingCharacters(in: .whitespaces)) ?? 0)
                    }
                    out.append(line)
                }
                continue
            }
            if line.trimmingCharacters(in: .whitespaces).isEmpty {
                out.append(line)
                continue
            }
            guard let resolved = URL(string: line, relativeTo: base)?.absoluteURL else {
                out.append(line)
                continue
            }
            if isMaster {
                out.append(toCustom(resolved).absoluteString)
            } else {
                out.append(segmentURL(resolved, mode: mode, token: segmentToken).absoluteString)
            }
        }
        return Result(text: out.joined(separator: "\n") + "\n", isMaster: isMaster, segmentDurations: isMaster ? [] : durations)
    }

    private static func segmentURL(_ url: URL, mode: SegmentMode, token: String?) -> URL {
        switch mode {
        case .loader, .redirect, .redirectQuery:
            return toCustom(url)
        case .query:
            guard let token else { return url }
            return withToken(url, token)
        }
    }

    /// `url` with `token` as its segment-token query parameter (replacing any already there).
    static func withToken(_ url: URL, _ token: String) -> URL {
        guard var c = URLComponents(url: url, resolvingAgainstBaseURL: true) else { return url }
        var items = (c.queryItems ?? []).filter { $0.name != segmentTokenParameter }
        items.append(URLQueryItem(name: segmentTokenParameter, value: token))
        c.queryItems = items
        // URLComponents leaves "+" alone in a query, where servers may read it as a space.
        c.percentEncodedQuery = c.percentEncodedQuery?.replacingOccurrences(of: "+", with: "%2B")
        return c.url ?? url
    }

    /// Replaces the value of the quoted URI="..." attribute of a tag line.
    private static func replacingURIAttribute(_ line: String, base: URL, _ transform: (URL) -> URL) -> String {
        guard let start = line.range(of: "URI=\"") else { return line }
        guard let end = line.range(of: "\"", range: start.upperBound..<line.endIndex) else { return line }
        let value = String(line[start.upperBound..<end.lowerBound])
        guard let resolved = URL(string: value, relativeTo: base)?.absoluteURL else { return line }
        return line.replacingCharacters(in: start.upperBound..<end.lowerBound, with: transform(resolved).absoluteString)
    }

    /// The index of the segment that holds `position` seconds, or -1 when unknown.
    static func segmentIndex(at position: Double, durations: [Double]) -> Int {
        guard !durations.isEmpty, position >= 0 else { return -1 }
        var t = 0.0
        for (i, d) in durations.enumerated() {
            t += d
            if position < t { return i }
        }
        return durations.count - 1
    }
}
