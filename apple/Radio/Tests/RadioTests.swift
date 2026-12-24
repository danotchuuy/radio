import SwiftUI
import XCTest
@testable import Radio

final class PKCETests: XCTestCase {
    func testVerifierIsUnreservedAndLongEnough() {
        let v = PKCE.verifier()
        XCTAssertEqual(v.count, 43)
        XCTAssertNil(v.rangeOfCharacter(from: CharacterSet(charactersIn: "+/=")))
        XCTAssertNotEqual(v, PKCE.verifier())
    }

    func testChallengeMatchesRFC7636Example() {
        // RFC 7636 appendix B.
        XCTAssertEqual(PKCE.challenge(for: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
                       "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM")
    }

    func testHashedNonceIsHexSHA256() {
        XCTAssertEqual(PKCE.hashedNonce("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
    }
}

final class AuthCallbackTests: XCTestCase {
    let scheme = "com.danotchuuy.radio"

    func testCode() {
        XCTAssertEqual(AuthCallback(url: URL(string: "com.danotchuuy.radio://auth/callback?code=abc")!, scheme: scheme), .code("abc"))
    }

    func testError() {
        XCTAssertEqual(AuthCallback(url: URL(string: "com.danotchuuy.radio://auth/callback?error=conflict")!, scheme: scheme), .error("conflict"))
    }

    func testRejectsOtherSchemesAndPaths() {
        XCTAssertNil(AuthCallback(url: URL(string: "https://auth/callback?code=abc")!, scheme: scheme))
        XCTAssertNil(AuthCallback(url: URL(string: "com.danotchuuy.radio://auth/other?code=abc")!, scheme: scheme))
        XCTAssertNil(AuthCallback(url: URL(string: "com.danotchuuy.radio://auth/callback")!, scheme: scheme))
    }
}

final class DeepLinkTests: XCTestCase {
    let s = "com.danotchuuy.radio"

    func testLinks() {
        XCTAssertEqual(DeepLink(url: URL(string: "com.danotchuuy.radio://artist/band")!, scheme: s), .artist("band"))
        XCTAssertEqual(DeepLink(url: URL(string: "com.danotchuuy.radio://release/r1?play=1")!, scheme: s), .release("r1", play: true))
        XCTAssertEqual(DeepLink(url: URL(string: "com.danotchuuy.radio://release/r1")!, scheme: s), .release("r1", play: false))
        XCTAssertEqual(DeepLink(url: URL(string: "com.danotchuuy.radio://signin")!, scheme: s), .signIn)
        XCTAssertNil(DeepLink(url: URL(string: "com.danotchuuy.radio://auth/callback?code=x")!, scheme: s))
        XCTAssertNil(DeepLink(url: URL(string: "https://artist/band")!, scheme: s))
    }

    func testRelativeMediaURL() {
        XCTAssertEqual(absoluteURL(URL(string: "https://cdn.example.com/a.jpg"))?.absoluteString, "https://cdn.example.com/a.jpg")
        XCTAssertEqual(absoluteURL(URL(string: "/media/a.jpg"))?.path, "/media/a.jpg")
        XCTAssertNotNil(absoluteURL(URL(string: "/media/a.jpg"))?.scheme)
    }
}

final class APIClientTests: XCTestCase {
    func client(token: String?) -> APIClient {
        APIClient(baseURL: URL(string: "https://radio.example.com")!, token: token)
    }

    func testBearerRequestHasNoCSRFHeader() throws {
        let r = try client(token: "tok").request("POST", "api/play/t1", body: ["device": "x"])
        XCTAssertEqual(r.value(forHTTPHeaderField: "Authorization"), "Bearer tok")
        XCTAssertNil(r.value(forHTTPHeaderField: "X-Requested-With"))
        XCTAssertEqual(r.url?.absoluteString, "https://radio.example.com/api/play/t1")
        XCTAssertEqual(try JSONSerialization.jsonObject(with: r.httpBody!) as? [String: String], ["device": "x"])
    }

    func testSignedOutPostSendsCSRFHeader() throws {
        let r = try client(token: nil).request("POST", "api/auth/email/start")
        XCTAssertNil(r.value(forHTTPHeaderField: "Authorization"))
        XCTAssertEqual(r.value(forHTTPHeaderField: "X-Requested-With"), "radio")
        XCTAssertEqual(r.httpBody, Data("{}".utf8))
    }

    func testQueryIsEncoded() throws {
        let r = try client(token: nil).request("GET", "api/search", query: ["q": "rock & roll"])
        XCTAssertEqual(r.url?.query, "q=rock%20%26%20roll")
    }

    func testErrorBodyIsDecoded() {
        let http = HTTPURLResponse(url: URL(string: "https://x")!, statusCode: 402, httpVersion: nil, headerFields: ["Retry-After": "3"])!
        let e = APIClient.error(http, Data(#"{"error":{"code":"membership_required","message":"Needs a membership."}}"#.utf8))
        XCTAssertEqual(e, APIError(status: 402, code: "membership_required", message: "Needs a membership.", retryAfter: 3))
        XCTAssertNil(APIClient.error(HTTPURLResponse(url: URL(string: "https://x")!, statusCode: 204, httpVersion: nil, headerFields: nil)!, Data()))
    }

    func testErrorWithoutBody() {
        let http = HTTPURLResponse(url: URL(string: "https://x")!, statusCode: 502, httpVersion: nil, headerFields: nil)!
        XCTAssertEqual(APIClient.error(http, Data("<html>".utf8))?.code, "http_502")
    }
}

final class ModelDecodingTests: XCTestCase {
    func testReleaseDecodes() throws {
        let json = #"""
        {"id":"r1","artist":{"id":"a1","slug":"band","name":"Band","imageUrl":null},"title":"First","kind":"ep",
         "artworkUrl":"https://cdn.example.com/a.jpg","artworkColor":"#336699","releaseDate":"2026-03-01",
         "twitchTier":null,"patreonMinCents":null,"genres":["rock"],"publishAt":null,
         "tracks":[{"id":"t1","artist":{"id":"a1","slug":"band","name":"Band","imageUrl":null},"releaseId":"r1",
           "title":"One","position":1,"durationMs":185000,"credits":[],"status":"live","previewUrl":null,
           "artworkUrl":null,"ownArtwork":false,"hasLyrics":true}]}
        """#
        let r = try JSON.decoder.decode(Release.self, from: Data(json.utf8))
        XCTAssertEqual(r.kindLabel, "EP")
        XCTAssertEqual(r.year, "2026")
        XCTAssertEqual(r.tracks.first?.duration, 185)
        XCTAssertTrue(r.tracks.first?.isLive == true)
    }

    func testAppSessionAndDates() throws {
        let json = #"""
        {"sessionToken":"s","me":{"user":{"id":"u","email":"a@example.com","displayName":"A","isAdmin":false,
          "artistId":null,"membership":{"status":"active","active":true,"currentPeriodEnd":"2027-01-01T00:00:00Z","cancelAtPeriodEnd":false},
          "freshUntil":"2026-12-24T10:00:00.123Z","twitch":null,"patreon":null}}}
        """#
        let s = try JSON.decoder.decode(AppSession.self, from: Data(json.utf8))
        XCTAssertEqual(s.me.user?.membership?.active, true)
        XCTAssertNotNil(s.me.user?.freshUntil)
    }

    func testHexColor() {
        XCTAssertNotNil(Color(hex: "#336699"))
        XCTAssertNil(Color(hex: "336699"))
        XCTAssertNil(Color(hex: "#zzzzzz"))
        XCTAssertNil(Color(hex: nil))
    }

    func testFormatTime() {
        XCTAssertEqual(formatTime(0), "0:00")
        XCTAssertEqual(formatTime(185.9), "3:05")
        XCTAssertEqual(formatTime(.nan), "0:00")
    }

    func testEmailCheck() {
        XCTAssertTrue(looksLikeEmail("a@example.com"))
        XCTAssertFalse(looksLikeEmail("a@example"))
        XCTAssertFalse(looksLikeEmail("@example.com"))
        XCTAssertFalse(looksLikeEmail("a b@example.com"))
    }
}

final class PlaylistRewriterTests: XCTestCase {
    let base = URL(string: "https://media.example.com/tracks/t1/index.m3u8")!

    func testMediaPlaylistMovesKeyAndSegmentsToCustomScheme() {
        let pl = """
        #EXTM3U
        #EXT-X-TARGETDURATION:6
        #EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x1
        #EXTINF:6.000,
        seg_000.ts
        #EXTINF:4.5,
        seg_001.ts
        #EXT-X-ENDLIST
        """
        let out = PlaylistRewriter.rewrite(pl, base: base)
        XCTAssertFalse(out.isMaster)
        XCTAssertEqual(out.segmentDurations, [6, 4.5])
        XCTAssertTrue(out.text.contains(#"URI="rhlss://media.example.com/tracks/t1/key""#))
        XCTAssertTrue(out.text.contains("\nrhlss://media.example.com/tracks/t1/seg_000.ts\n"))
        XCTAssertFalse(out.text.contains("https://"))
    }

    func testMasterPlaylist() {
        let out = PlaylistRewriter.rewrite("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nlow/index.m3u8\n", base: base)
        XCTAssertTrue(out.isMaster)
        XCTAssertTrue(out.text.contains("rhlss://media.example.com/tracks/t1/low/index.m3u8"))
        XCTAssertEqual(out.segmentDurations, [])
    }

    func testSchemesRoundTrip() {
        let u = URL(string: "https://cdn.example.com/a/seg_1.ts?x=1")!
        XCTAssertEqual(PlaylistRewriter.toNetwork(PlaylistRewriter.toCustom(u)), u)
        XCTAssertEqual(PlaylistRewriter.toCustom(URL(string: "http://127.0.0.1/x")!).scheme, "rhls")
        XCTAssertNil(PlaylistRewriter.toNetwork(u))
    }

    func testWithTokenReplacesAndEncodesPlus() {
        let u = URL(string: "https://cdn.example.com/seg_1.ts?st=old&x=1")!
        let out = PlaylistRewriter.withToken(u, "a+b.c")
        XCTAssertEqual(out.absoluteString, "https://cdn.example.com/seg_1.ts?x=1&st=a%2Bb.c")
    }

    func testSegmentIndex() {
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 0, durations: [6, 6, 3]), 0)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 6, durations: [6, 6, 3]), 1)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 100, durations: [6, 6, 3]), 2)
        XCTAssertEqual(PlaylistRewriter.segmentIndex(at: 1, durations: []), -1)
    }

    func testLoaderKinds() {
        XCTAssertEqual(HLSResourceLoader.kind(of: base), .playlist)
        XCTAssertEqual(HLSResourceLoader.kind(of: URL(string: "rhlss://m/t/key")!), .key)
        XCTAssertEqual(HLSResourceLoader.kind(of: URL(string: "rhlss://m/t/seg_001.ts")!), .segment)
    }
}

final class PlayTokenTests: XCTestCase {
    func testRenewalReplacesBoth() {
        let now = Date()
        let t = PlayToken(token: "p1", segmentToken: "s1", expiresAt: now)
        XCTAssertTrue(t.apply(HeartbeatResponse(token: "p2", segmentToken: "s2", expiresAt: now.addingTimeInterval(60))))
        XCTAssertEqual(t.current, "p2")
        XCTAssertEqual(t.segment, "s2")
    }

    func testEmptyAndOlderRenewalsAreIgnored() {
        let now = Date()
        let t = PlayToken(token: "p1", segmentToken: "s1", expiresAt: now)
        XCTAssertFalse(t.apply(HeartbeatResponse()))
        XCTAssertFalse(t.apply(HeartbeatResponse(token: "p0", segmentToken: "s0", expiresAt: now.addingTimeInterval(-1))))
        XCTAssertEqual(t.current, "p1")
        XCTAssertEqual(t.segment, "s1")
    }

    func testRenewalWithoutSegmentTokenClearsIt() {
        let t = PlayToken(token: "p1", segmentToken: "s1", expiresAt: Date())
        t.apply(HeartbeatResponse(token: "p2", segmentToken: nil, expiresAt: Date().addingTimeInterval(60)))
        XCTAssertNil(t.segment)
    }
}

final class PlayQueueTests: XCTestCase {
    func track(_ id: String, live: Bool = true) -> Track {
        Track(id: id, artist: ArtistCard(id: "a", slug: "a", name: "A", imageUrl: nil), releaseId: nil, title: id,
              position: 1, durationMs: 1000, status: live ? "live" : "processing", previewUrl: nil,
              artworkUrl: nil, artworkColor: nil, hasLyrics: false)
    }

    func testReplaceSkipsTracksThatAreNotLive() {
        var q = PlayQueue()
        q.replace(with: [track("1"), track("2", live: false), track("3")], startingAt: track("3"))
        XCTAssertEqual(q.tracks.map(\.id), ["1", "3"])
        XCTAssertEqual(q.current?.id, "3")
    }

    func testAdvanceStopsAtEndWithoutRepeat() {
        var q = PlayQueue()
        q.replace(with: [track("1"), track("2")], startingAt: nil)
        XCTAssertTrue(q.advanceAfterFinish())
        XCTAssertEqual(q.current?.id, "2")
        XCTAssertFalse(q.advanceAfterFinish())
        XCTAssertEqual(q.current?.id, "2")
    }

    func testRepeatModes() {
        var q = PlayQueue()
        q.replace(with: [track("1"), track("2")], startingAt: track("2"))
        q.repeatMode = .one
        XCTAssertTrue(q.advanceAfterFinish())
        XCTAssertEqual(q.current?.id, "2")
        XCTAssertTrue(q.next(), "the next button moves on even with repeat-one")
        XCTAssertEqual(q.current?.id, "1")
        q.repeatMode = .all
        XCTAssertTrue(q.previous())
        XCTAssertEqual(q.current?.id, "2")
    }

    func testPlayNextAndRemove() {
        var q = PlayQueue()
        q.replace(with: [track("1"), track("2")], startingAt: nil)
        q.playNext(track("x"))
        XCTAssertEqual(q.tracks.map(\.id), ["1", "x", "2"])
        XCTAssertEqual(Array(q.upNext.map(\.id)), ["x", "2"])
        q.remove(at: 0)
        XCTAssertEqual(q.current?.id, "x")
        q.remove(at: 1)
        q.remove(at: 0)
        XCTAssertNil(q.current)
    }

    func testAppendToEmptyStarts() {
        var q = PlayQueue()
        q.append(track("1"))
        XCTAssertEqual(q.current?.id, "1")
    }
}
