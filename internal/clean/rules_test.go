package clean

import (
	"reflect"
	"testing"
)

func TestApply(t *testing.T) {
	r := Default()

	tests := []struct {
		name     string
		in       string
		want     string
		wantGone []string
	}{
		{
			name:     "utm family",
			in:       "https://example.com/post?utm_source=news&utm_medium=email&id=7",
			want:     "https://example.com/post?id=7",
			wantGone: []string{"utm_source", "utm_medium"},
		},
		{
			name:     "blank utm value still goes",
			in:       "https://example.com/?utm_source=",
			want:     "https://example.com/",
			wantGone: []string{"utm_source"},
		},
		{
			name:     "substack internals are host scoped",
			in:       "https://foo.substack.com/p/hi?publication_id=1&post_id=2&r=abc&isFreemail=true&triedRedirect=true",
			want:     "https://foo.substack.com/p/hi",
			wantGone: []string{"publication_id", "post_id", "r", "isFreemail", "triedRedirect"},
		},
		{
			name: "short names survive off their host",
			in:   "https://example.com/s?r=1&si=x&source=y&post_id=3",
			want: "https://example.com/s?r=1&si=x&source=y&post_id=3",
		},
		{
			name:     "medium source",
			in:       "https://x.medium.com/post-1?source=user_profile_page----43----abc---",
			want:     "https://x.medium.com/post-1",
			wantGone: []string{"source"},
		},
		{
			name:     "youtube si",
			in:       "https://www.youtube.com/watch?v=YgsgyhA4LpU&si=xyz",
			want:     "https://www.youtube.com/watch?v=YgsgyhA4LpU",
			wantGone: []string{"si"},
		},
		{
			// Bare ref is deliberately not a built-in rule: on some sites it is
			// functional. Users opt in with --remove ref.
			name: "bare ref survives by default",
			in:   "https://pointc.co/post/?ref=werd.io",
			want: "https://pointc.co/post/?ref=werd.io",
		},
		{
			name: "clean url untouched",
			in:   "https://example.com/a?q=1",
			want: "https://example.com/a?q=1",
		},
		{
			name: "no query",
			in:   "https://example.com/a",
			want: "https://example.com/a",
		},
		{
			name:     "escaping and order preserved",
			in:       "https://example.com/s?z=a+b&utm_source=x&a=%2Fslash",
			want:     "https://example.com/s?z=a+b&a=%2Fslash",
			wantGone: []string{"utm_source"},
		},
		{
			name:     "duplicate tracking names reported once",
			in:       "https://example.com/?utm_source=a&utm_source=b",
			want:     "https://example.com/",
			wantGone: []string{"utm_source"},
		},
		{
			name:     "fragment kept",
			in:       "https://example.com/p?utm_campaign=c#section-2",
			want:     "https://example.com/p#section-2",
			wantGone: []string{"utm_campaign"},
		},
		{
			name:     "prefix rules catch uncommon utm",
			in:       "https://example.com/?utm_nonsense=1&keep=2",
			want:     "https://example.com/?keep=2",
			wantGone: []string{"utm_nonsense"},
		},
		{
			name:     "case insensitive names",
			in:       "https://example.com/?UTM_Source=x&FBclid=y",
			want:     "https://example.com/",
			wantGone: []string{"UTM_Source", "FBclid"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gone, err := r.Apply(tc.in)
			if err != nil {
				t.Fatalf("Apply() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Apply() = %q, want %q", got, tc.want)
			}
			if !reflect.DeepEqual(gone, tc.wantGone) {
				t.Errorf("removed = %v, want %v", gone, tc.wantGone)
			}
		})
	}
}

func TestApplyRejectsGarbage(t *testing.T) {
	r := Default()
	if _, _, err := r.Apply("http://[::1"); err == nil {
		t.Fatal("expected an error for an unparseable URL")
	}
}

func TestAddHostParams(t *testing.T) {
	r := Default()
	r.AddHostParams("example.com", "gca-ft")
	got, gone, err := r.Apply("https://news.example.com/a?gca-ft=261&keep=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://news.example.com/a?keep=1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if len(gone) != 1 || gone[0] != "gca-ft" {
		t.Errorf("removed = %v", gone)
	}
}

func TestRefIsOptIn(t *testing.T) {
	r := Default()
	r.AddParam("ref")
	got, gone, err := r.Apply("https://pointc.co/post/?ref=werd.io")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://pointc.co/post/"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if len(gone) != 1 || gone[0] != "ref" {
		t.Errorf("removed = %v", gone)
	}
}

func TestAddParam(t *testing.T) {
	r := Default()
	r.AddParam("campaign_id")
	got, _, err := r.Apply("https://example.com/?campaign_id=9&ok=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/?ok=1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestClearURLSProvider(t *testing.T) {
	doc := []byte(`{
	  "Example": {
	    "urlPattern": "^https?:\\/\\/([a-z0-9-]+\\.)*example\\.com",
	    "rules": ["^tracking="],
	    "rawRules": ["&raw=1"],
	    "exceptions": ["[?&]keep="]
	  },
	  "WholeSite": {
	    "urlPattern": "wholesite\\.test",
	    "completeProvider": true
	  },
	  "Broken": { "urlPattern": "([unclosed" }
	}`)

	providers, skipped, err := LoadClearURLS(doc)
	if err != nil {
		t.Fatalf("LoadClearURLS() error = %v", err)
	}
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v, want exactly the broken provider", skipped)
	}

	r := Default()
	r.AddProviders(providers...)

	got, gone, err := r.Apply("https://example.com/a?tracking=x&raw=1&q=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/a?q=1"; got != want {
		t.Errorf("got %q, want %q (removed %v)", got, want, gone)
	}

	// Exceptions win over provider rules.
	got, _, err = r.Apply("https://example.com/a?tracking=x&keep=me")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/a?tracking=x&keep=me"; got != want {
		t.Errorf("exception not honoured: got %q, want %q", got, want)
	}

	// completeProvider drops the whole query.
	got, gone, err = r.Apply("https://wholesite.test/x?a=1&b=2")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://wholesite.test/x"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if !reflect.DeepEqual(gone, []string{"a", "b"}) {
		t.Errorf("removed = %v", gone)
	}

	// Providers must not touch unrelated hosts.
	got, _, err = r.Apply("https://other.test/?tracking=x")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://other.test/?tracking=x"; got != want {
		t.Errorf("provider leaked to another host: got %q", got)
	}
}

func TestClearURLSWrappedDocument(t *testing.T) {
	doc := []byte(`{
	  "providers": {
	    "Site": { "urlPattern": "site\\.test", "rules": ["^tag[0-9]+="] },
	    "Nameless": { "rules": ["^x="] }
	  }
	}`)

	providers, skipped, err := LoadClearURLS(doc)
	if err != nil {
		t.Fatalf("LoadClearURLS() error = %v", err)
	}
	if len(providers) != 1 {
		t.Fatalf("providers = %d, want 1 (the entry without a urlPattern must be skipped)", len(providers))
	}
	if len(skipped) != 1 {
		t.Errorf("skipped = %v", skipped)
	}

	r := Default()
	r.AddProviders(providers...)

	got, gone, err := r.Apply("https://site.test/a?tag1=x&keep=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://site.test/a?keep=1"; got != want {
		t.Errorf("got %q, want %q (removed %v)", got, want, gone)
	}

	// The patternless provider must not leak onto other hosts.
	got, _, err = r.Apply("https://other.test/?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://other.test/?x=1"; got != want {
		t.Errorf("patternless provider leaked: got %q, want %q", got, want)
	}
}

// Regression test: unanchored matching ate YouTube's v= parameter, because the
// rule "kw" appeared inside a video id.
func TestClearURLSRulesMatchWholeParameterName(t *testing.T) {
	doc := []byte(`{"providers": {"YouTube": {
	  "urlPattern": "youtube\\.com",
	  "rules": ["kw", "si", "pp", "feature"]
	}}}`)
	providers, _, err := LoadClearURLS(doc)
	if err != nil {
		t.Fatal(err)
	}
	r := Default()
	r.AddProviders(providers...)

	got, gone, err := r.Apply("https://www.youtube.com/watch?v=dl2PjWkwphc&si=abc&kw=shoes")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://www.youtube.com/watch?v=dl2PjWkwphc"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(gone) != 2 {
		t.Errorf("removed = %v, want si and kw", gone)
	}
}

func TestKeepOverridesEveryRule(t *testing.T) {
	r := Default()
	r.AddKeep("utm_source")
	got, gone, err := r.Apply("https://example.com/?utm_source=x&fbclid=y")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/?utm_source=x"; got != want {
		t.Errorf("got %q, want %q (removed %v)", got, want, gone)
	}
}

func TestKeepHostIsScoped(t *testing.T) {
	r := Default()
	r.AddKeepHost("substack.com", "r")
	got, _, err := r.Apply("https://foo.substack.com/p/x?r=1&post_id=2")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://foo.substack.com/p/x?r=1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// The same name elsewhere is still stripped only if a rule says so; here it
	// must not be stripped by the substack-scoped keep leaking out.
	got, _, err = r.Apply("https://other.test/?r=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://other.test/?r=1"; got != want {
		t.Errorf("keep leaked to another host: got %q", got)
	}
}

func TestKeepBeatsRulesFile(t *testing.T) {
	doc := []byte(`{"providers":{"T":{"urlPattern":"t\\.test","rules":["kw"]}}}`)
	providers, _, err := LoadClearURLS(doc)
	if err != nil {
		t.Fatal(err)
	}
	r := Default()
	r.AddProviders(providers...)
	r.AddKeep("kw")

	got, _, err := r.Apply("https://t.test/?kw=x&si=y")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://t.test/?kw=x&si=y"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReason(t *testing.T) {
	r := Default()
	r.AddKeep("kept")

	cases := []struct{ raw, name, want string }{
		{"https://example.com/?utm_source=a", "utm_source", "built-in"},
		{"https://example.com/?fbclid=a", "fbclid", "built-in"},
		{"https://foo.substack.com/p/x?r=1", "r", "built-in (host rule)"},
		{"https://example.com/?q=1", "q", ""},
		{"https://example.com/?kept=1", "kept", ""},
	}
	for _, tc := range cases {
		if got := r.Reason(tc.raw, tc.name); got != tc.want {
			t.Errorf("Reason(%q, %q) = %q, want %q", tc.raw, tc.name, got, tc.want)
		}
	}
}
