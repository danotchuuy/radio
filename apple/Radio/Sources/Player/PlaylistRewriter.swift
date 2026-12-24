import Foundation

/// Rewrites the site's HLS playlists so a resource loader can add the playback token.
///
/// AVPlayer calls an `AVAssetResourceLoaderDelegate` only for URLs it cannot load itself, so the
/// playlist, the key and the segments move to a custom scheme (`rhlss://` for `https://`,
/// `rhls://` for `http://`). The loader fetches the playlist and key with the bearer token, and
/// answers each segment with a redirect to its real https URL carrying the segment token in
/// `?st=`: AVPlayer cannot take segment bytes from a loader (CoreMedia -12881), and drops headers
/// on redirects. See apple/PlaybackTest/README.md for the measurements.
enum PlaylistRewriter {
    static let secureScheme = "rhlss"
    static let plainScheme = "rhls"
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
        var isMaster: Bool
        /// Each media segment's duration, in order (empty for a master playlist).
        var segmentDurations: [Double]
    }

    /// Rewrites one playlist fetched from `base` (its real URL): every URI moves to the custom scheme.
    static func rewrite(_ playlist: String, base: URL) -> Result {
        var out: [String] = []
        var durations: [Double] = []
        let isMaster = playlist.contains("#EXT-X-STREAM-INF")
        var lines = playlist.components(separatedBy: "\n")
        if lines.last == "" { lines.removeLast() }

        for raw in lines {
            let line = raw.trimmingCharacters(in: CharacterSet(charactersIn: "\r"))
            if line.hasPrefix("#") {
                if line.contains("URI=\"") {
                    out.append(replacingURIAttribute(line, base: base))
                } else {
                    if line.hasPrefix("#EXTINF:") {
                        let value = line.dropFirst("#EXTINF:".count).split(separator: ",", maxSplits: 1).first ?? ""
                        durations.append(Double(value.trimmingCharacters(in: .whitespaces)) ?? 0)
                    }
                    out.append(line)
                }
                continue
            }
            guard !line.trimmingCharacters(in: .whitespaces).isEmpty,
                  let resolved = URL(string: line, relativeTo: base)?.absoluteURL else {
                out.append(line)
                continue
            }
            out.append(toCustom(resolved).absoluteString)
        }
        return Result(text: out.joined(separator: "\n") + "\n", isMaster: isMaster, segmentDurations: isMaster ? [] : durations)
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

    private static func replacingURIAttribute(_ line: String, base: URL) -> String {
        guard let start = line.range(of: "URI=\""),
              let end = line.range(of: "\"", range: start.upperBound..<line.endIndex) else { return line }
        let value = String(line[start.upperBound..<end.lowerBound])
        guard let resolved = URL(string: value, relativeTo: base)?.absoluteURL else { return line }
        return line.replacingCharacters(in: start.upperBound..<end.lowerBound, with: toCustom(resolved).absoluteString)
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
