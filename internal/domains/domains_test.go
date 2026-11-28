package domains

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOneReadsASiteOutOfWhatWasPasted(t *testing.T) {
	for in, want := range map[string]string{
		"youtube.com":                         "youtube.com",
		"  YouTube.COM ":                      "youtube.com",
		"https://www.youtube.com/watch?v=abc": "www.youtube.com",
		"http://user:pw@example.org:8080/x#y": "example.org",
		"*.example.com":                       "example.com",
		".example.com.":                       "example.com",
		"a-b.c1.example.co.uk":                "a-b.c1.example.co.uk",
	} {
		if got, ok := One(in); !ok || got != want {
			t.Errorf("One(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "localhost", "192.168.1.1", "1.2.3.4:80", "exa mple.com", "-a.com", "a..com", "例子.中国", "https://", "a.b_c.com"} {
		if got, ok := One(in); ok {
			t.Errorf("One(%q) = %q, should not be a site", in, got)
		}
	}
}

func TestParseTakesManyAndKeepsTheOrderWithoutRepeats(t *testing.T) {
	ok, bad := Parse("a.com, b.com\nA.com https://c.com/x  nope ;d.org，e.org")
	if !reflect.DeepEqual(ok, []string{"a.com", "b.com", "c.com", "d.org", "e.org"}) || !reflect.DeepEqual(bad, []string{"nope"}) {
		t.Errorf("ok %v bad %v", ok, bad)
	}
}

func TestBaseOfAHost(t *testing.T) {
	for in, want := range map[string]string{
		"www.youtube.com":         "youtube.com",
		"r3---sn.googlevideo.com": "googlevideo.com",
		"example.com":             "example.com",
		"www.bbc.co.uk":           "bbc.co.uk",
		"news.sina.com.cn":        "sina.com.cn",
		"a.b.example.cn":          "example.cn",
		"1.2.3.4":                 "1.2.3.4",
	} {
		if got := Base(in); got != want {
			t.Errorf("Base(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHeadMakesRulesInOrderAndSaysWhoseLineIsWhose(t *testing.T) {
	var many []string
	for i := 0; i < 10; i++ {
		many = append(many, "d"+string(rune('a'+i))+".com")
	}
	head, owners := Head([]Group{
		{Name: "one", Target: "direct", Domains: []string{"a.com", "b.com"}},
		{Name: "empty", Target: "proxy"},
		{Name: "two", Target: "claude", Domains: many},
	}, nil)
	// A blank line between groups and after them: their rules are never merged.
	lines := strings.Split(strings.TrimRight(head, "\n"), "\n")
	if len(lines) != 4 || lines[0] != "direct domain:a.com domain:b.com" || lines[1] != "" ||
		!strings.HasPrefix(lines[2], "claude domain:da.com") || !strings.HasPrefix(lines[3], "claude domain:di.com") || !strings.HasSuffix(head, "\n\n") {
		t.Fatalf("head %q", head)
	}
	if !reflect.DeepEqual(owners, []int{0, 2, 2, 2, 2}) {
		t.Errorf("owners %v", owners)
	}
	if h, o := Head(nil, nil); h != "" || o != nil {
		t.Error("no groups, no rules")
	}
}

func TestSaveAndLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "domains.json")
	if g, err := Load(p); err != nil || g != nil {
		t.Fatalf("a missing file is no groups: %v %v", g, err)
	}
	in := []Group{{Name: "AI", Target: "claude", Domains: []string{"a.com"}, Sets: []string{"geosite-x"}}, {Name: "直连", Target: "direct"}}
	if err := Save(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(p)
	if err != nil || !reflect.DeepEqual(out, in) {
		t.Errorf("%v %v", out, err)
	}
	c := Copy(out)
	c[0].Domains[0] = "changed.com"
	if out[0].Domains[0] != "a.com" {
		t.Error("the copy shares its sites")
	}
}

func TestHeadWritesSetsAfterTheSitesOfTheirGroup(t *testing.T) {
	head, owners := Head([]Group{
		{Name: "g", Target: "claude", Domains: []string{"a.com"}, Sets: []string{"geosite-x", "geosite-y@cn"}},
		{Name: "h", Target: "direct", Sets: []string{"geosite-z"}},
	}, nil)
	want := "claude domain:a.com\nclaude set:geosite-x set:geosite-y@cn\n\ndirect set:geosite-z\n\n"
	if head != want || !reflect.DeepEqual(owners, []int{0, 0, 1, 1, 1}) {
		t.Errorf("head %q owners %v", head, owners)
	}
	c := Copy([]Group{{Name: "g", Sets: []string{"geosite-x"}}})
	c[0].Sets[0] = "changed"
	if Copy(c)[0].Sets[0] != "changed" {
		t.Error("copy keeps sets")
	}
}

// A group's other rules go on lines of their own kind, quoted where they have spaces.
func TestAGroupsOtherRulesAreLinesOfOneKind(t *testing.T) {
	head, owners := Head([]Group{{Name: "a", Target: "uk", Domains: []string{"a.example"},
		Rules: []string{"process:App", "full:api.example", "process:App Helper (GPU)", "cidr:203.0.113.0/24"}}}, nil)
	want := "uk domain:a.example\nuk process:App process:\"App Helper (GPU)\"\nuk full:api.example\nuk cidr:203.0.113.0/24\n\n"
	if head != want || len(owners) != 5 {
		t.Errorf("got\n%s%v", head, owners)
	}
	c := Copy([]Group{{Name: "a", Rules: []string{"process:x"}, App: "lib"}})
	if len(c[0].Rules) != 1 || c[0].App != "lib" {
		t.Errorf("copy lost them: %+v", c)
	}
}

// A group that blocks is marked first, and the sites it excepts are sent
// direct just above it, for its programs only (a program AND a site).
func TestBlockingGroupsGoFirstWithTheirExceptions(t *testing.T) {
	gs := []Group{
		{Name: "a", Target: "direct", Domains: []string{"a.example"}},
		{Name: "p", Target: "block", Rules: []string{"process:Pail", "process:pail desktop", "cidr:10.0.0.0/8"},
			Except: []string{"files.example", "full:s3.example.net"}},
	}
	text, owners := Head(gs, nil)
	want := "direct first process:Pail process:\"pail desktop\" domain:files.example full:s3.example.net\n" +
		"block first process:Pail process:\"pail desktop\"\n" +
		"block first cidr:10.0.0.0/8\n\n" +
		"direct domain:a.example\n\n"
	if text != want {
		t.Errorf("head:\n%s\nwant:\n%s", text, want)
	}
	// Written by tier, the lines still name the group's place in the list.
	if len(owners) != strings.Count(text, "\n") || owners[0] != 1 || owners[2] != 1 || owners[4] != 0 {
		t.Errorf("owners %v", owners)
	}
	if o := CheckOrder(gs, nil); o[0].Name != "p" || o[1].Name != "a" {
		t.Errorf("check order %v", o)
	}
}

// A group sent to a protected route (one with a gate) is checked after those
// that block and before every other group, wherever it is in the list.
func TestProtectedGroupsComeAfterBlocksAndBeforeTheRest(t *testing.T) {
	gs := []Group{
		{Name: "broad", Target: "google", Domains: []string{"claude.ai"}},
		{Name: "claude", Target: "anthropic", Domains: []string{"claude.ai"}},
		{Name: "pail", Target: "block", Rules: []string{"process:Pail"}},
	}
	prot := map[string]bool{"anthropic": true}
	text, owners := Head(gs, prot)
	want := "block first process:Pail\n\nanthropic first domain:claude.ai\n\ngoogle domain:claude.ai\n\n"
	if text != want {
		t.Errorf("head:\n%s\nwant:\n%s", text, want)
	}
	if owners[0] != 2 || owners[2] != 1 || owners[4] != 0 {
		t.Errorf("owners %v", owners)
	}
	var names []string
	for _, g := range CheckOrder(gs, prot) {
		names = append(names, g.Name)
	}
	if strings.Join(names, " ") != "pail claude broad" {
		t.Errorf("check order %v", names)
	}
}
