import XCTest
@testable import RadioPlaybackTest

final class PlaylistRewriterTests: XCTestCase {
    let base = URL(string: "https://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/index.m3u8")!
    let media = """
    #EXTM3U
    #EXT-X-VERSION:3
    #EXT-X-TARGETDURATION:6
    #EXT-X-MEDIA-SEQUENCE:0
    #EXT-X-PLAYLIST-TYPE:VOD
    #EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x00000000000000000000000000000000
    #EXTINF:6.000000,
    seg_00000.ts
    #EXTINF:5.500000,
    seg_00001.ts
    #EXT-X-ENDLIST

    """

    func testSchemesRoundTrip() {
        let custom = PlaylistRewriter.toCustom(base)
        XCTAssertEqual(custom.scheme, "rhlss")
        XCTAssertEqual(PlaylistRewriter.toNetwork(custom), base)
        let local = URL(string: "http://127.0.0.1:8765/a/index.m3u8")!
        XCTAssertEqual(PlaylistRewriter.toCustom(local).absoluteString, "rhls://127.0.0.1:8765/a/index.m3u8")
        XCTAssertNil(PlaylistRewriter.toNetwork(base), "a network URL is not a custom one")
    }

    func testKeyAlwaysGoesThroughTheLoader() {
        for mode in SegmentMode.allCases {
            let out = PlaylistRewriter.rewrite(media, base: base, mode: mode, segmentToken: "t")
            XCTAssertTrue(out.text.contains(#"URI="rhlss://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/key""#), "\(mode)")
            XCTAssertTrue(out.text.contains("IV=0x00000000000000000000000000000000"), "other attributes kept")
        }
    }

    func testQueryModeKeepsSegmentsOnHTTPSWithTheToken() {
        let out = PlaylistRewriter.rewrite(media, base: base, mode: .query, segmentToken: "a.b-c_d")
        XCTAssertTrue(out.text.contains("\nhttps://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/seg_00000.ts?st=a.b-c_d\n"))
        XCTAssertTrue(out.text.contains("seg_00001.ts?st=a.b-c_d"))
        XCTAssertFalse(out.isMaster)
        XCTAssertEqual(out.segmentDurations, [6.0, 5.5])
        XCTAssertTrue(out.text.hasSuffix("#EXT-X-ENDLIST\n"))
    }

    func testQueryModeEncodesPlusAndReplacesAnOldToken() {
        let seg = URL(string: "https://cdn.example.com/x/seg_00000.ts?st=old")!
        let pl = "#EXTM3U\n#EXTINF:6,\n\(seg.absoluteString)\n"
        let out = PlaylistRewriter.rewrite(pl, base: base, mode: .query, segmentToken: "a+b")
        XCTAssertTrue(out.text.contains("seg_00000.ts?st=a%2Bb\n"), out.text)
        XCTAssertFalse(out.text.contains("old"))
    }

    func testLoaderModesMoveSegmentsToTheCustomScheme() {
        for mode in [SegmentMode.loader, .redirect, .redirectQuery] {
            let out = PlaylistRewriter.rewrite(media, base: base, mode: mode, segmentToken: "t")
            XCTAssertTrue(out.text.contains("\nrhlss://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/seg_00000.ts\n"))
            XCTAssertFalse(out.text.contains("st="))
        }
    }

    func testRedirectQueryKeepsSegmentsCustomAndAddsTheTokenAtRedirectTime() {
        let out = PlaylistRewriter.rewrite(media, base: base, mode: .redirectQuery, segmentToken: "t")
        XCTAssertTrue(out.text.contains("\nrhlss://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/seg_00001.ts\n"))
        let seg = URL(string: "https://cdn.example.com/x/seg_00001.ts")!
        XCTAssertEqual(PlaylistRewriter.withToken(seg, "new").absoluteString, "https://cdn.example.com/x/seg_00001.ts?st=new")
        XCTAssertEqual(PlaylistRewriter.withToken(PlaylistRewriter.withToken(seg, "old"), "new").absoluteString,
                       "https://cdn.example.com/x/seg_00001.ts?st=new", "a renewed token replaces the old one")
    }

    func testMasterPlaylistVariantsGoThroughTheLoader() {
        let master = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=160000,CODECS=\"mp4a.40.2\"\naudio/index.m3u8\n"
        let out = PlaylistRewriter.rewrite(master, base: base, mode: .query, segmentToken: "t")
        XCTAssertTrue(out.isMaster)
        XCTAssertTrue(out.text.contains("rhlss://cdn.example.com/hls/11111111-2222-3333-4444-555555555555/audio/index.m3u8"))
        XCTAssertEqual(out.segmentDurations, [])
    }

    func testCRLFPlaylists() {
        let out = PlaylistRewriter.rewrite(media.replacingOccurrences(of: "\n", with: "\r\n"), base: base, mode: .query, segmentToken: "t")
        XCTAssertEqual(out.segmentDurations, [6.0, 5.5])
        XCTAssertFalse(out.text.contains("\r"))
    }

    func testSegmentIndex() {
        let d = [6.0, 6.0, 3.0]
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 0, durations: d), 0)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 5.99, durations: d), 0)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 6, durations: d), 1)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 14, durations: d), 2)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 99, durations: d), 2)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 1, durations: []), -1)
    }

    func testResourceKinds() {
        XCTAssertEqual(HLSResourceLoader.kind(of: URL(string: "rhlss://c/hls/t/index.m3u8")!), .playlist)
        XCTAssertEqual(HLSResourceLoader.kind(of: URL(string: "rhlss://c/hls/t/key")!), .key)
        XCTAssertEqual(HLSResourceLoader.kind(of: URL(string: "rhlss://c/hls/t/seg_00003.ts")!), .segment)
    }
}

final class PlayTokenTests: XCTestCase {
    let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    func testEmptyHeartbeatKeepsTheToken() {
        let tok = PlayToken(token: "a", segmentToken: "sa", expiresAt: t0)
        XCTAssertFalse(tok.apply(HeartbeatResponse()))
        XCTAssertEqual(tok.current, "a")
        XCTAssertEqual(tok.segment, "sa")
    }

    func testRenewalReplacesTheToken() {
        let tok = PlayToken(token: "a", segmentToken: "sa", expiresAt: t0)
        XCTAssertTrue(tok.apply(HeartbeatResponse(token: "b", segmentToken: "sb", expiresAt: t0.addingTimeInterval(1200))))
        XCTAssertEqual(tok.current, "b")
        XCTAssertEqual(tok.segment, "sb", "renewed together")
        XCTAssertEqual(tok.expiry, t0.addingTimeInterval(1200))
    }

    func testAnOlderRenewalNeverReplacesANewerOne() {
        let tok = PlayToken(token: "a", segmentToken: "sa", expiresAt: t0)
        tok.apply(HeartbeatResponse(token: "c", segmentToken: "sc", expiresAt: t0.addingTimeInterval(1300)))
        XCTAssertFalse(tok.apply(HeartbeatResponse(token: "b", segmentToken: "sb", expiresAt: t0.addingTimeInterval(1200))))
        XCTAssertEqual(tok.current, "c")
        XCTAssertEqual(tok.segment, "sc")
    }

    func testARenewalWithoutASegmentTokenNeverLeavesTheOldOne() {
        let tok = PlayToken(token: "a", segmentToken: "sa", expiresAt: t0)
        XCTAssertTrue(tok.apply(HeartbeatResponse(token: "b", expiresAt: t0.addingTimeInterval(1200))))
        XCTAssertNil(tok.segment, "an old segment token would expire before the new play token")
    }

    func testExpiry() {
        let tok = PlayToken(token: "a", segmentToken: "sa", expiresAt: t0)
        XCTAssertFalse(tok.isExpired(at: t0.addingTimeInterval(-1)))
        XCTAssertTrue(tok.isExpired(at: t0))
        XCTAssertFalse(PlayToken(token: "a", segmentToken: "sa", expiresAt: nil).isExpired(at: .distantFuture))
    }

    func testHeartbeatDecodesServerDates() throws {
        let json = #"{"token":"x","segmentToken":"s","expiresAt":"2027-01-02T03:04:05Z"}"#
        let hb = try JSON.decoder.decode(HeartbeatResponse.self, from: Data(json.utf8))
        XCTAssertEqual(hb.token, "x")
        XCTAssertEqual(hb.segmentToken, "s")
        XCTAssertEqual(hb.expiresAt, ISO8601DateFormatter().date(from: "2027-01-02T03:04:05Z"))
        let empty = try JSON.decoder.decode(HeartbeatResponse.self, from: Data("{}".utf8))
        XCTAssertNil(empty.token)
        XCTAssertNil(empty.segmentToken)
    }

    func testGrantDecodesTheSegmentToken() throws {
        let json = #"{"sessionId":"s1","playlistUrl":"https://cdn.example.com/hls/t/index.m3u8","token":"p","segmentToken":"sg","expiresAt":"2027-01-02T03:04:05.123Z","heartbeatSeconds":10}"#
        let g = try JSON.decoder.decode(PlayGrant.self, from: Data(json.utf8))
        XCTAssertEqual(g.token, "p")
        XCTAssertEqual(g.segmentToken, "sg")
        XCTAssertEqual(g.heartbeatSeconds, 10)
    }

    func testAPIErrorAdvice() {
        XCTAssertTrue(APIError(status: 409, code: "conflict", message: "").advice.contains("ended"))
        XCTAssertTrue(APIError(status: 429, code: "rate_limited", message: "", retryAfter: 2).advice.contains("2 s"))
    }
}
