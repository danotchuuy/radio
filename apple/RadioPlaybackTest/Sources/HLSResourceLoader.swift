import AVFoundation
import Foundation

/// Serves the custom-scheme requests AVPlayer makes for one play session.
///
/// AVPlayer has no supported way to add request headers, so the playlist URL is moved to a
/// custom scheme (see `PlaylistRewriter`) and this delegate fetches playlists and the key itself,
/// with `Authorization: Bearer <play token>`. Segments follow `mode`.
final class HLSResourceLoader: NSObject, AVAssetResourceLoaderDelegate, @unchecked Sendable {
    let queue = DispatchQueue(label: "hls.loader")
    let token: PlayToken
    let mode: SegmentMode
    /// A separate token for segment URLs in `.query` mode. When nil, the play token current at
    /// the time the playlist is (re)loaded is used.
    let segmentToken: String?
    private let session: URLSession
    private let log: @Sendable (String) -> Void

    /// Request counts by kind, for the findings.
    private(set) var counts: [String: Int] = [:]
    /// Segment durations of the media playlist, once it has been loaded.
    private(set) var segmentDurations: [Double] = []
    private var tasks: [ObjectIdentifier: URLSessionDataTask] = [:]

    init(token: PlayToken, mode: SegmentMode, segmentToken: String?, log: @escaping @Sendable (String) -> Void) {
        self.token = token
        self.mode = mode
        self.segmentToken = segmentToken
        self.log = log
        let cfg = URLSessionConfiguration.ephemeral
        cfg.requestCachePolicy = .reloadIgnoringLocalCacheData
        session = URLSession(configuration: cfg)
    }

    enum Kind: String { case playlist, key, segment }

    static func kind(of url: URL) -> Kind {
        if url.pathExtension.lowercased() == "m3u8" { return .playlist }
        if url.lastPathComponent == "key" { return .key }
        return .segment
    }

    // MARK: AVAssetResourceLoaderDelegate

    func resourceLoader(_ loader: AVAssetResourceLoader, shouldWaitForLoadingOfRequestedResource req: AVAssetResourceLoadingRequest) -> Bool {
        guard let url = req.request.url, PlaylistRewriter.isCustom(url), let net = PlaylistRewriter.toNetwork(url) else {
            return false
        }
        let kind = Self.kind(of: url)
        counts[kind.rawValue, default: 0] += 1
        let range = req.dataRequest.map { "range \($0.requestedOffset)+\($0.requestedLength)\($0.requestsAllDataToEndOfResource ? " (to end)" : "")" } ?? ""
        log("loader: \(kind.rawValue) \(net.lastPathComponent) \(range)")

        if kind == .segment && (mode == .redirect || mode == .redirectQuery) {
            // Hand AVFoundation the real URL. In `.redirect` the header on the redirect request is
            // a test (AVFoundation drops it); `.redirectQuery` puts the current token in the URL.
            let target = mode == .redirectQuery ? PlaylistRewriter.withToken(net, token.current) : net
            var redirect = URLRequest(url: target)
            redirect.setValue("Bearer \(token.current)", forHTTPHeaderField: "Authorization")
            req.redirect = redirect
            req.response = HTTPURLResponse(url: url, statusCode: 302, httpVersion: "HTTP/1.1", headerFields: ["Location": target.absoluteString])
            req.finishLoading()
            return true
        }
        fetch(req, url: net, kind: kind, attempt: 1)
        return true
    }

    func resourceLoader(_ loader: AVAssetResourceLoader, didCancel req: AVAssetResourceLoadingRequest) {
        tasks.removeValue(forKey: ObjectIdentifier(req))?.cancel()
    }

    func resourceLoader(_ loader: AVAssetResourceLoader, shouldWaitForRenewalOfRequestedResource renewalRequest: AVAssetResourceRenewalRequest) -> Bool {
        resourceLoader(loader, shouldWaitForLoadingOfRequestedResource: renewalRequest)
    }

    // MARK: Fetching

    private func fetch(_ req: AVAssetResourceLoadingRequest, url: URL, kind: Kind, attempt: Int) {
        var r = URLRequest(url: url)
        r.setValue("Bearer \(token.current)", forHTTPHeaderField: "Authorization")
        if kind == .segment, let d = req.dataRequest, !d.requestsAllDataToEndOfResource || d.requestedOffset > 0 {
            let end = d.requestsAllDataToEndOfResource ? "" : String(d.requestedOffset + Int64(d.requestedLength) - 1)
            r.setValue("bytes=\(d.requestedOffset)-\(end)", forHTTPHeaderField: "Range")
        }
        let task = session.dataTask(with: r) { [weak self] data, resp, err in
            guard let self else { return }
            self.queue.async { self.finish(req, url: url, kind: kind, attempt: attempt, data: data, resp: resp, err: err) }
        }
        tasks[ObjectIdentifier(req)] = task
        task.resume()
    }

    private func finish(_ req: AVAssetResourceLoadingRequest, url: URL, kind: Kind, attempt: Int, data: Data?, resp: URLResponse?, err: Error?) {
        tasks.removeValue(forKey: ObjectIdentifier(req))
        if req.isCancelled { return }
        if let err {
            log("loader: \(kind.rawValue) failed: \(err.localizedDescription)")
            req.finishLoading(with: err)
            return
        }
        guard let http = resp as? HTTPURLResponse, let data else {
            req.finishLoading(with: URLError(.badServerResponse))
            return
        }
        if http.statusCode == 429, attempt < 4 {
            // The Worker limits segment speed per session; wait as told and try again.
            let wait = http.value(forHTTPHeaderField: "Retry-After").flatMap(Double.init) ?? 1
            log("loader: 429 on \(kind.rawValue), retrying in \(wait) s")
            queue.asyncAfter(deadline: .now() + wait) { self.fetch(req, url: url, kind: kind, attempt: attempt + 1) }
            return
        }
        guard (200..<300).contains(http.statusCode) else {
            do { try SiteAPI.check(http, data) } catch {
                log("loader: \(kind.rawValue) \(url.lastPathComponent) answered \(error.localizedDescription)")
                req.finishLoading(with: error)
            }
            return
        }

        switch kind {
        case .playlist:
            let text = String(decoding: data, as: UTF8.self)
            let out = PlaylistRewriter.rewrite(text, base: url, mode: mode, segmentToken: segmentToken ?? token.current)
            if !out.isMaster { segmentDurations = out.segmentDurations }
            log("loader: playlist rewritten (\(out.isMaster ? "master" : "\(out.segmentDurations.count) segments"), mode \(mode.rawValue))")
            req.contentInformationRequest?.contentType = "public.m3u-playlist"
            req.contentInformationRequest?.contentLength = Int64(out.text.utf8.count)
            req.contentInformationRequest?.isByteRangeAccessSupported = false
            req.dataRequest?.respond(with: Data(out.text.utf8))
        case .key:
            log("loader: key fetched (\(data.count) bytes) with the bearer token")
            req.contentInformationRequest?.contentLength = Int64(data.count)
            req.contentInformationRequest?.isByteRangeAccessSupported = false
            req.dataRequest?.respond(with: data)
        case .segment:
            // Only reached in `.loader` mode: serve the bytes ourselves.
            let total = http.value(forHTTPHeaderField: "Content-Range")
                .flatMap { $0.split(separator: "/").last }.flatMap { Int64($0) } ?? Int64(data.count)
            req.contentInformationRequest?.contentType = "public.mpeg-2-transport-stream"
            req.contentInformationRequest?.contentLength = total
            req.contentInformationRequest?.isByteRangeAccessSupported = true
            req.dataRequest?.respond(with: data)
            log("loader: segment served by the loader (\(data.count) bytes)")
        }
        req.finishLoading()
    }
}
