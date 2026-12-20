// Package clean decides which query parameters in a URL are tracking noise and
// strips them, leaving everything else byte-for-byte as it was.
package clean

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// Rules is a set of tracking-parameter rules. The zero value is unusable; use
// Default, then layer extra rules on with AddHostParams and AddProviders.
type Rules struct {
	params    map[string]bool            // exact parameter names, lowercased
	prefixes  []string                   // parameter name prefixes, lowercased
	hosts     map[string]map[string]bool // host suffix -> parameter names
	keep      map[string]bool            // parameters the user wants left alone
	keepHosts map[string]map[string]bool // host suffix -> parameters left alone
	providers []*Provider                // ClearURLs-style rules, matched on the whole URL
}

// Provider mirrors one entry of the ClearURLs rules file.
//
// Only a subset of ClearURLs semantics is implemented: urlPattern, rules,
// rawRules, exceptions and completeProvider. Referral marketing and
// redirection rules are parsed but deliberately ignored, because rewriting a
// URL to a different URL is not something a bookmark cleaner should guess at.
type Provider struct {
	Name             string   `json:"-"`
	URLPattern       string   `json:"urlPattern"`
	CompleteProvider bool     `json:"completeProvider"`
	Rules            []string `json:"rules"`
	RawRules         []string `json:"rawRules"`
	Exceptions       []string `json:"exceptions"`

	pattern    *regexp.Regexp
	rules      []providerRule
	rawRules   []*regexp.Regexp
	exceptions []*regexp.Regexp
}

// providerRule is one ClearURLS "rules" entry. Upstream expresses these as
// regular expressions over parameter *names*, matched in full: a rule of "kw"
// means the parameter called kw, not any name containing "kw". Treating them as
// unanchored matches over name=value pairs silently eats load-bearing
// parameters, so the distinction matters.
type providerRule struct {
	re      *regexp.Regexp
	segment bool // rule written in segment form (contains "="), matched against name=value
}

// hostScoped are the parameters that only make sense as tracking on a specific
// site. Keeping them scoped avoids breaking unrelated sites that use the same
// common names (source, ref, r, si) for real purposes.
var hostScoped = map[string][]string{
	"substack.com": {"publication_id", "post_id", "r", "isfreemail", "triedredirect"},
	"medium.com":   {"source"},
	"youtube.com":  {"si", "pp"},
	"youtu.be":     {"si"},
	"patreon.com":  {"post_id"},
}

// globalParams are tracking parameters regardless of site.
var globalParams = []string{
	"fbclid", "gclid", "dclid", "gbraid", "wbraid", "msclkid", "twclid",
	"yclid", "igshid", "igsh", "_hsenc", "_hsmi", "hsctatracking", "mkt_tok",
	"mc_cid", "mc_eid", "_ga", "_gl", "ref_src", "ref_url", "spm", "cmpid",
	"s_cid", "vero_id", "oly_anon_id", "oly_enc_id", "rb_clickid", "srsltid",
	"wbraid", "gclsrc", "pk_campaign", "pk_kwd", "mtm_campaign", "mtm_source",
	"matomo_campaign", "sc_cid", "sms_source", "sms_click", "sc_channel",
	"sc_campaign", "vgo_ee", "ck_subscriber_id", "trk", "trkcampaign",
}

// Deliberately absent: bare "ref". ClearURLS does not strip it either, because
// on some sites it is functional rather than attribution. Add it per run with
// --remove ref, or per host with --remove "example.com:ref".

// globalPrefixes are matched against the start of a parameter name.
var globalPrefixes = []string{"utm_", "gs_", "piwik_", "hsa_", "at_", "wt_mc"}

// Default returns the built-in ruleset.
func Default() *Rules {
	r := &Rules{
		params: make(map[string]bool, len(globalParams)),
		hosts:  make(map[string]map[string]bool, len(hostScoped)),
	}
	for _, p := range globalParams {
		r.params[strings.ToLower(p)] = true
	}
	for _, p := range globalPrefixes {
		r.prefixes = append(r.prefixes, strings.ToLower(p))
	}
	for host, names := range hostScoped {
		r.AddHostParams(host, names...)
	}
	return r
}

// Empty returns a ruleset with nothing in it, so callers can run a rules file
// (ClearURLS, say) on its own without the built-in defaults.
func Empty() *Rules {
	return &Rules{
		params:    map[string]bool{},
		hosts:     map[string]map[string]bool{},
		keep:      map[string]bool{},
		keepHosts: map[string]map[string]bool{},
	}
}

// AddKeep protects parameters from removal, regardless of which rule would have
// removed them. This is the escape hatch for a site where a "tracking"
// parameter turns out to be load-bearing.
func (r *Rules) AddKeep(params ...string) {
	if r.keep == nil {
		r.keep = map[string]bool{}
	}
	for _, p := range params {
		r.keep[strings.ToLower(strings.TrimSpace(p))] = true
	}
}

// AddKeepHost protects parameters from removal on one host and its subdomains.
func (r *Rules) AddKeepHost(host string, params ...string) {
	if r.keepHosts == nil {
		r.keepHosts = map[string]map[string]bool{}
	}
	host = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(host), "www."))
	set, ok := r.keepHosts[host]
	if !ok {
		set = map[string]bool{}
		r.keepHosts[host] = set
	}
	for _, p := range params {
		set[strings.ToLower(strings.TrimSpace(p))] = true
	}
}

// kept reports whether the user has protected this parameter on this host.
func (r *Rules) kept(host, name string) bool {
	if r.keep[name] {
		return true
	}
	for key, set := range r.keepHosts {
		if (host == key || strings.HasSuffix(host, "."+key)) && set[name] {
			return true
		}
	}
	return false
}

// Reason says why a parameter would be removed from raw, for the "params"
// inventory. It returns "" when the parameter would be kept. Provider reasons
// name the ClearURLs provider, so it is obvious which engine would act.
func (r *Rules) Reason(raw, name string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	lower := strings.ToLower(name)
	if r.kept(host, lower) {
		return ""
	}
	switch {
	case r.params[lower]:
		return "built-in"
	case hasPrefix(lower, r.prefixes):
		return "built-in"
	case r.hostParams(host)[lower]:
		return "built-in (host rule)"
	}
	for _, p := range r.providers {
		if p.pattern == nil || !p.pattern.MatchString(raw) || exempt(p, raw) {
			continue
		}
		for _, rule := range p.rules {
			subject := name
			if rule.segment {
				subject = name + "="
			}
			if rule.re.MatchString(subject) {
				return "ClearURLs: " + p.Name
			}
		}
	}
	return ""
}

// AddHostParams scopes extra tracking parameter names to a host and its
// subdomains.
func (r *Rules) AddHostParams(host string, params ...string) {
	host = strings.ToLower(strings.TrimPrefix(host, "www."))
	set, ok := r.hosts[host]
	if !ok {
		set = make(map[string]bool, len(params))
		r.hosts[host] = set
	}
	for _, p := range params {
		set[strings.ToLower(p)] = true
	}
}

// AddParam adds a parameter name that is tracking everywhere.
func (r *Rules) AddParam(params ...string) {
	for _, p := range params {
		r.params[strings.ToLower(p)] = true
	}
}

// AddProviders attaches ClearURLs-style providers.
func (r *Rules) AddProviders(ps ...*Provider) {
	r.providers = append(r.providers, ps...)
}

// Apply returns raw with tracking parameters removed, plus the names of the
// parameters it removed. When nothing matches, the input is returned unchanged
// and the removed slice is empty.
//
// Untouched parts of the URL are preserved exactly as supplied: remaining query
// segments keep their original escaping and order, so a clean run produces the
// smallest possible diff.
func (r *Rules) Apply(raw string) (string, []string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return raw, nil, fmt.Errorf("parse url: %w", err)
	}
	if u.RawQuery == "" && len(r.providers) == 0 {
		return raw, nil, nil
	}

	// Providers may rewrite the URL wholesale via rawRules, which ClearURLS
	// applies to the entire URL string (scheme and all), not just the query.
	work := raw
	var matched []*Provider
	for _, p := range r.providers {
		if p.pattern == nil || !p.pattern.MatchString(raw) {
			continue
		}
		// ClearURLS exceptions are URL-wide: if one matches, the provider does
		// not apply at all, which is how a site's own exceptions protect pages
		// that legitimately need their query string.
		if exempt(p, raw) {
			continue
		}
		matched = append(matched, p)
		if p.CompleteProvider {
			// The provider's whole query string is noise.
			gone := removedNames(u.RawQuery)
			u.RawQuery = ""
			return u.String(), gone, nil
		}
		for _, re := range p.rawRules {
			if next := re.ReplaceAllString(work, ""); next != work {
				work = next
			}
		}
	}
	if work != raw {
		if reparsed, err := url.Parse(work); err == nil {
			u = reparsed
		}
	}

	host := strings.ToLower(u.Hostname())
	hostParams := r.hostParams(host)

	var kept, removed []string
	for _, seg := range strings.Split(u.RawQuery, "&") {
		if seg == "" {
			continue
		}
		name := seg
		if i := strings.IndexByte(seg, '='); i >= 0 {
			name = seg[:i]
		}
		decoded := decode(name)
		lower := strings.ToLower(decoded)

		if r.kept(host, lower) {
			kept = append(kept, seg)
			continue
		}
		switch {
		case r.params[lower], hostParams[lower], hasPrefix(lower, r.prefixes), matchesProviderRule(matched, decoded, seg):
			removed = append(removed, decoded)
		default:
			kept = append(kept, seg)
		}
	}

	if len(removed) == 0 && work == raw {
		return raw, nil, nil
	}
	u.RawQuery = strings.Join(kept, "&")
	final := u.String()
	if final == raw {
		return raw, nil, nil
	}
	if work != raw {
		// rawRules dropped parameters wholesale, so work out which names went.
		removed = append(removed, vanishedParams(raw, final)...)
	}
	return final, dedupe(removed), nil
}

// vanishedParams names the parameters present in oldRaw but absent from newRaw.
func vanishedParams(oldRaw, newRaw string) []string {
	oldURL, err1 := url.Parse(oldRaw)
	newURL, err2 := url.Parse(newRaw)
	if err1 != nil || err2 != nil {
		return nil
	}
	kept := make(map[string]bool)
	for _, name := range paramNames(newURL.RawQuery) {
		kept[strings.ToLower(name)] = true
	}
	var gone []string
	for _, name := range paramNames(oldURL.RawQuery) {
		if !kept[strings.ToLower(name)] {
			gone = append(gone, name)
		}
	}
	return gone
}

// paramNames lists the (decoded) parameter names in a query string.
func paramNames(query string) []string {
	var names []string
	for _, seg := range strings.Split(query, "&") {
		if seg == "" {
			continue
		}
		if i := strings.IndexByte(seg, '='); i >= 0 {
			seg = seg[:i]
		}
		names = append(names, decode(seg))
	}
	return names
}

// hostParams returns the parameter set that applies to host, following
// subdomain matching (a rule on "substack.com" covers "foo.substack.com").
func (r *Rules) hostParams(host string) map[string]bool {
	var merged map[string]bool
	for key, set := range r.hosts {
		if host == key || strings.HasSuffix(host, "."+key) {
			if merged == nil {
				merged = make(map[string]bool, len(set))
			}
			for p := range set {
				merged[p] = true
			}
		}
	}
	return merged
}

// matchesProviderRule reports whether any matching provider marks this
// parameter as noise. name is the decoded parameter name, seg the raw pair.
func matchesProviderRule(providers []*Provider, name, seg string) bool {
	for _, p := range providers {
		for _, rule := range p.rules {
			subject := name
			if rule.segment {
				subject = seg
			}
			if rule.re.MatchString(subject) {
				return true
			}
		}
	}
	return false
}

func exempt(p *Provider, raw string) bool {
	for _, re := range p.exceptions {
		if re.MatchString(raw) {
			return true
		}
	}
	return false
}

func hasPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func decode(s string) string {
	if d, err := url.QueryUnescape(s); err == nil {
		return d
	}
	return s
}

// removedNames reports every parameter name in a query string, used when a
// provider drops the query wholesale.
func removedNames(query string) []string {
	return dedupe(paramNames(query))
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0]
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// LoadClearURLS compiles a ClearURLs rules document (ClearURLs/Rules
// data.minify.json) into providers. Rules that fail to compile are returned in
// skipped rather than aborting the load, so a single bad upstream regex does not
// disable the whole file.
func LoadClearURLS(data []byte) ([]*Provider, []string, error) {
	doc, err := parseClearURLSDoc(data)
	if err != nil {
		return nil, nil, err
	}
	var providers []*Provider
	var skipped []string
	for name, p := range doc {
		if p == nil {
			continue
		}
		p.Name = name
		if p.URLPattern == "" {
			// An empty pattern would compile and then match every URL, which is
			// the opposite of what a rules file should do.
			skipped = append(skipped, name+" (no urlPattern)")
			continue
		}
		pat, err := regexp.Compile(p.URLPattern)
		if err != nil {
			skipped = append(skipped, name+" (urlPattern)")
			continue
		}
		p.pattern = pat
		if p.rules, err = compileProviderRules(p.Rules); err != nil {
			skipped = append(skipped, name+" (rules)")
			continue
		}
		if p.rawRules, err = compileAll(p.RawRules); err != nil {
			skipped = append(skipped, name+" (rawRules)")
			continue
		}
		if p.exceptions, err = compileAll(p.Exceptions); err != nil {
			skipped = append(skipped, name+" (exceptions)")
			continue
		}
		providers = append(providers, p)
	}
	return providers, skipped, nil
}

// parseClearURLSDoc accepts both shapes seen in the wild: a bare map of
// providers, and the upstream {"providers": {...}} wrapper.
func parseClearURLSDoc(data []byte) (map[string]*Provider, error) {
	var wrapped struct {
		Providers map[string]*Provider `json:"providers"`
	}
	if err := json.Unmarshal(data, &wrapped); err == nil && len(wrapped.Providers) > 0 {
		return wrapped.Providers, nil
	}
	var bare map[string]*Provider
	if err := json.Unmarshal(data, &bare); err != nil {
		return nil, fmt.Errorf("parse ClearURLS rules: %w", err)
	}
	return bare, nil
}

// LoadClearURLSFile is LoadClearURLS for a file on disk.
func LoadClearURLSFile(path string) ([]*Provider, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return LoadClearURLS(data)
}

// compileProviderRules compiles ClearURLS "rules" entries with full-name
// anchoring, except for entries written in segment form.
func compileProviderRules(exprs []string) ([]providerRule, error) {
	out := make([]providerRule, 0, len(exprs))
	for _, e := range exprs {
		segment := strings.Contains(e, "=")
		pattern := e
		if !segment {
			pattern = "^(?:" + e + ")$"
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
		out = append(out, providerRule{re: re, segment: segment})
	}
	return out, nil
}

func compileAll(exprs []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(exprs))
	for _, e := range exprs {
		re, err := regexp.Compile(e)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}
