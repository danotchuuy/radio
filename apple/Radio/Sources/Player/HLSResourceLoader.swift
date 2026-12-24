import AVFoundation
import Foundation

/// Serves AVPlayer's custom-scheme requests for one play session (see `PlaylistRewriter`).
final class HLSResourceLoader: NSObject, AVAssetResourceLoaderDelegate, @unchecked Sendable {
    let queue = DispatchQueue(label: "com.danotchuuy.radio.hls")
    let token: PlayToken
    private let session: URLSession
    /// Each segment's duration, once the media playlist has loaded (read on `queue`).
    private(set) var segmentDurations: [Double] = []
    private var tasks: [ObjectIdentifier: URLSessionDataTask] = [:]
    /// Told about answers that end playback (401, 403, 404 from the Worker).
    var onFatal: (@Sendable (APIError) -> Void)?

    init(token: PlayToken) {
        self.token = token
        let cfg = URLSessionConfiguration.ephemeral
        cfg.requestCachePolicy = .reloadIgnoringLocalCacheData
        session = URLSession(configuration: cfg)
    }

    enum Kind { case playlist, key, segment }

    static func kind(of url: URL) -> Kind {
        if url.pathExtension.lowercased() == "m3u8" { return .playlist }
        if url.lastPathComponent == "key" { return .key }
        return .segment
    }

    func resourceLoader(_ loader: AVAssetResourceLoader, shouldWaitForLoadingOfRequestedResource req: AVAssetResourceLoadingRequest) -> Bool {
        guard let url = req.request.url, PlaylistRewriter.isCustom(url), let net = PlaylistRewriter.toNetwork(url) else {
            return false
        }
        let kind = Self.kind(of: url)
        if kind == .segment {
            // Redirect to the real URL with the segment token current right now; AVPlayer fetches it.
            let target = token.segment.map { PlaylistRewriter.withToken(net, $0) } ?? net
            req.redirect = URLRequest(url: target)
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

    private func fetch(_ req: AVAssetResourceLoadingRequest, url: URL, kind: Kind, attempt: Int) {
        var r = URLRequest(url: url)
        r.setValue("Bearer \(token.current)", forHTTPHeaderField: "Authorization")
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
        if let err { req.finishLoading(with: err); return }
        guard let http = resp as? HTTPURLResponse, let data else {
            req.finishLoading(with: URLError(.badServerResponse))
            return
        }
        if let e = APIClient.error(http, data) {
            if e.status == 429 || (e.status == 401 && attempt < 3) {
                // 429: the Worker's segment pace. 401: the token may have just been renewed.
                let wait = e.retryAfter ?? 1
                queue.asyncAfter(deadline: .now() + wait) { self.fetch(req, url: url, kind: kind, attempt: attempt + 1) }
                return
            }
            onFatal?(e)
            req.finishLoading(with: e)
            return
        }
        switch kind {
        case .playlist:
            let out = PlaylistRewriter.rewrite(String(decoding: data, as: UTF8.self), base: url)
            if !out.isMaster { segmentDurations = out.segmentDurations }
            req.contentInformationRequest?.contentType = "public.m3u-playlist"
            req.contentInformationRequest?.contentLength = Int64(out.text.utf8.count)
            req.contentInformationRequest?.isByteRangeAccessSupported = false
            req.dataRequest?.respond(with: Data(out.text.utf8))
        case .key:
            req.contentInformationRequest?.contentLength = Int64(data.count)
            req.contentInformationRequest?.isByteRangeAccessSupported = false
            req.dataRequest?.respond(with: data)
        case .segment:
            break // segments are redirected, never fetched here
        }
        req.finishLoading()
    }
}
