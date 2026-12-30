package main

import "testing"

func TestRotationScore(t *testing.T) {
	good := monitorSource{InitOK: true, Status: "available", Platforms: []monitorPlatform{{"tx", true, 2000}, {"wy", true, 2000}, {"kg", true, 1000}}}
	weak := monitorSource{InitOK: true, Status: "partial", Platforms: []monitorPlatform{{"tx", false, 0}, {"wy", true, 9000}}}
	dead := monitorSource{InitOK: true, Status: "unavailable", Platforms: []monitorPlatform{{"tx", true, 100}}}
	noInit := monitorSource{Status: "available", Platforms: []monitorPlatform{{"tx", true, 100}}}
	if good.score() <= weak.score() || dead.score() >= 0 || noInit.score() >= 0 {
		t.Fatal(good.score(), weak.score(), dead.score(), noInit.score())
	}
	remote := "https://example.com/a.js"
	if (monitorSource{ID: "x"}).scriptURL() != rotationScriptBase+"x.js" ||
		(monitorSource{Remote: true, SourceURL: &remote}).scriptURL() != remote {
		t.Fatal("script url")
	}
}

func TestRotationConfig(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir, dir+"/keys")
	defer a.db.Close()
	cfg := a.rotation()
	if cfg.Enabled || cfg.Count != 2 || cfg.Hours != 4 {
		t.Fatal(cfg)
	}
	count, hours := 3, 6
	if e := a.saveRotation(Request{Enabled: false, Count: &count, Hours: &hours}); e != nil {
		t.Fatal(e)
	}
	cfg = a.rotation()
	if cfg.Count != 3 || cfg.Hours != 6 {
		t.Fatal(cfg)
	}
	bad := 9
	if a.saveRotation(Request{Count: &bad, Hours: &hours}) == nil {
		t.Fatal("count range")
	}
	// Auto sources are replaced wholesale, manual ones stay.
	a.db.Exec("insert into sources(id,name,body,enabled,auto) values('m','手动','x',1,0),('a','自动','y',1,1)")
	list := a.sources(false)
	if len(list) != 2 {
		t.Fatal(len(list))
	}
	for _, s := range list {
		if (s.ID == "a") != s.Auto {
			t.Fatal(s)
		}
	}
}
