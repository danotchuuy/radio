package catalog

import "testing"

func TestCleanIdentifiers(t *testing.T) {
	for in, want := range map[string]string{"US-S1Z-99-00001": "USS1Z9900001", "gbaye 06 00012": "GBAYE0600012", "QZDA52412345": "QZDA52412345"} {
		if got, err := cleanISRC(in); err != nil || got != want {
			t.Errorf("isrc %q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "US-S1Z-99-0001", "U1-S1Z-99-00001", "US-S1Z-9A-00001", "USS1Z99000011", "uſs1z9900001"} {
		if _, err := cleanISRC(in); err == nil {
			t.Errorf("isrc %q accepted", in)
		}
	}
	// 036000291452 is the usual UPC-A example; 4006381333931 an EAN-13.
	for in, want := range map[string]string{"036000291452": "036000291452", "0 36000 29145 2": "036000291452", "4006381333931": "4006381333931"} {
		if got, err := cleanUPC(in); err != nil || got != want {
			t.Errorf("upc %q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"036000291453", "4006381333932", "12345", "03600029145X"} {
		if _, err := cleanUPC(in); err == nil {
			t.Errorf("upc %q accepted", in)
		}
	}
}

func TestIdentifiersThroughAPI(t *testing.T) {
	e := newEnv(t, 10)
	a, b := e.artist("isrc-a", "A"), e.artist("isrc-b", "B")
	rel := e.release(a, "Album", "1 day")
	t1 := e.track(a, &rel, "One", "live", 1)
	t2 := e.track(b, nil, "Other", "live", 1)
	type obj = map[string]any

	var tr Track
	e.want(200, e.do(a, "PATCH", "/api/artist/tracks/"+t1.String(), obj{"isrc": "us-s1z-99-00001"}, &tr), "set isrc")
	if tr.ISRC == nil || *tr.ISRC != "USS1Z9900001" {
		t.Fatalf("isrc %v", tr.ISRC)
	}
	e.want(422, e.do(a, "PATCH", "/api/artist/tracks/"+t1.String(), obj{"isrc": "nope"}, nil), "bad isrc")
	e.want(409, e.do(b, "PATCH", "/api/artist/tracks/"+t2.String(), obj{"isrc": "USS1Z9900001"}, nil), "taken isrc")
	// Once the first track is deleted its ISRC may be used again.
	e.exec(`UPDATE tracks SET deleted_at = now() WHERE id = $1`, t1)
	e.want(200, e.do(b, "PATCH", "/api/artist/tracks/"+t2.String(), obj{"isrc": "USS1Z9900001"}, &tr), "reuse isrc")
	tr = Track{}
	e.want(200, e.do(b, "PATCH", "/api/artist/tracks/"+t2.String(), obj{"isrc": ""}, &tr), "clear isrc")
	if tr.ISRC != nil {
		t.Fatalf("not cleared %v", *tr.ISRC)
	}

	var r Release
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+rel.String(), obj{"upc": "036000291452"}, &r), "set upc")
	if r.UPC == nil || *r.UPC != "036000291452" {
		t.Fatalf("upc %v", r.UPC)
	}
	e.want(422, e.do(a, "PATCH", "/api/artist/releases/"+rel.String(), obj{"upc": "036000291453"}, nil), "bad check digit")
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+rel.String(), obj{"title": "Kept"}, &r), "other field")
	if r.UPC == nil {
		t.Fatal("upc lost on an unrelated edit")
	}
	r = Release{}
	e.want(200, e.do(a, "PATCH", "/api/artist/releases/"+rel.String(), obj{"upc": nil}, &r), "clear upc")
	if r.UPC != nil {
		t.Fatal("upc not cleared")
	}
}
