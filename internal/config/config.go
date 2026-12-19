// Package config loads and validates the YAML configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	ModeEnforce = "enforce"
	ModeObserve = "observe"

	ExposeMarked = "marked"
	ExposeAll    = "all"

	RemovalDrain     = "drain"
	RemovalDelayed   = "delayed"
	RemovalImmediate = "immediate"
	RemovalManual    = "manual"
)

// ParamKinds are the values accepted in paramPatterns.
var ParamKinds = []string{"any", "uuid", "integer", "number", "date", "boolean"}

type Config struct {
	Interval Duration `yaml:"interval"`
	Timeout  Duration `yaml:"timeout"`
	Mode     string   `yaml:"mode"`
	// ConflictCheck lists every HTTPRoute in the cluster to warn about routes
	// that already expose the same paths.
	ConflictCheck *bool `yaml:"conflictCheck"`
	// Auth are the ways to authenticate, by name.
	Auth map[string]Provider `yaml:"auth"`
	// RateLimits are the profiles an operation can choose from.
	RateLimits map[string]RateLimit `yaml:"rateLimits"`
	Defaults   Settings             `yaml:"defaults"`
	Services   []Service            `yaml:"services"`
}

// Settings can be set under defaults and overridden by each service.
type Settings struct {
	ParentRefs        []ParentRef       `yaml:"parentRefs"`
	Hostnames         []string          `yaml:"hostnames"`
	Expose            string            `yaml:"expose"`
	Removal           Removal           `yaml:"removal"`
	MaxRemovalPercent *int              `yaml:"maxRemovalPercent"`
	Preflight         *bool             `yaml:"preflight"`
	ParamPatterns     map[string]string `yaml:"paramPatterns"`
	// Settle is how long the document must keep showing a more permissive
	// version of an operation it already had, before it is believed.
	Settle Duration `yaml:"settle"`
	// Timeouts are left to the gateway when not set.
	Timeouts Timeouts `yaml:"timeouts"`
	Rollout  Rollout  `yaml:"rollout"`
	// Strict leaves out operations with a parameter of unknown format.
	Strict *bool `yaml:"strict"`
	Auth   Auth  `yaml:"auth"`
	// RateLimit is the profile of operations that do not choose one.
	RateLimit string `yaml:"rateLimit"`
	// CORS is left to the services when not set.
	CORS *CORS `yaml:"cors"`
}

type Service struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
	// Service is the Kubernetes Service name; defaults to Name.
	Service    string      `yaml:"service"`
	Port       int         `yaml:"port"`
	Spec       SpecSource  `yaml:"spec"`
	Exclude    []string    `yaml:"exclude"`
	ExtraPaths []ExtraPath `yaml:"extraPaths"`
	// DenyPrefixes answer 404 for whatever is not published under them.
	DenyPrefixes []string `yaml:"denyPrefixes"`
	// Rules are obligations the document cannot loosen.
	Rules    []Rule `yaml:"rules"`
	Settings `yaml:",inline"`

	limits bool // there are rate limits to choose from
}

// SpecSource says where the OpenAPI document is: exactly one field is set.
type SpecSource struct {
	Path string `yaml:"path"`
	URL  string `yaml:"url"`
}

type ParentRef struct {
	Name        string `yaml:"name"`
	Namespace   string `yaml:"namespace"`
	SectionName string `yaml:"sectionName"`
}

type Removal struct {
	Policy string   `yaml:"policy"`
	After  Duration `yaml:"after"`
}

type Rollout struct {
	// ByVersion reads the document of each running version of the service and
	// sends every endpoint only to pods that have it.
	ByVersion *bool `yaml:"byVersion"`
	// ReadinessGate lets the controller open the gate of pods that wait for
	// their routes. It needs write access to the status of pods.
	ReadinessGate *bool `yaml:"readinessGate"`
}

type ExtraPath struct {
	Type  string `yaml:"type"`
	Value string `yaml:"value"`
	// Timeouts defaults to those of the service.
	Timeouts Timeouts `yaml:"timeouts"`
	// Auth is a provider or "none", required where auth is enabled.
	Auth   string   `yaml:"auth"`
	Scopes []string `yaml:"scopes"`
	// RateLimit is a profile or "none".
	RateLimit string `yaml:"rateLimit"`
}

type Timeouts struct {
	// Request is the whole time a request may take; 0s means no limit.
	Request *Limit `yaml:"request"`
}

// Limit is a duration in the form Gateway API writes it. Zero is allowed.
type Limit string

func (l *Limit) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %q is not a duration (use 30s, 5m, or 0s for no limit)", n.Line, n.Value)
	}
	if v < 0 || v > 24*time.Hour || v%time.Millisecond != 0 {
		return fmt.Errorf("line %d: must be between 0s and 24h, in whole milliseconds", n.Line)
	}
	s, ms := v/time.Second, v%time.Second/time.Millisecond
	switch {
	case ms == 0:
		*l = Limit(fmt.Sprintf("%ds", s))
	case s == 0:
		*l = Limit(fmt.Sprintf("%dms", ms))
	default:
		*l = Limit(fmt.Sprintf("%ds%dms", s, ms))
	}
	return nil
}

type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %q is not a duration (use 30s, 5m)", n.Line, n.Value)
	}
	if v <= 0 {
		return fmt.Errorf("line %d: duration must be positive", n.Line)
	}
	*d = Duration(v)
	return nil
}

// Gateway writes the duration the way Gateway API wants it.
func (d Duration) Gateway() string {
	if s := d.Std() / time.Second; d.Std()%time.Second == 0 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dms", max(1, d.Std()/time.Millisecond))
}

func (d Duration) Std() time.Duration { return time.Duration(d) }

// SpecURL is the address the document is downloaded from.
func (s Service) SpecURL() string {
	if s.Spec.URL != "" {
		return s.Spec.URL
	}
	return fmt.Sprintf("http://%s.%s.svc:%d%s", s.Service, s.Namespace, s.Port, s.Spec.Path)
}

func Load(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse rejects unknown fields: a typo must not silently change what is public.
func Parse(b []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty configuration")
		}
		return nil, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("only one YAML document is allowed")
	}
	c.setDefaults()
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) setDefaults() {
	def(&c.Interval, Duration(30*time.Second))
	def(&c.Timeout, Duration(10*time.Second))
	def(&c.Mode, ModeEnforce)
	defPtr(&c.ConflictCheck, true)
	c.providerDefaults()
	d := &c.Defaults
	def(&d.Expose, ExposeMarked)
	def(&d.Removal.Policy, RemovalDrain)
	def(&d.Removal.After, Duration(5*time.Minute))
	defPtr(&d.MaxRemovalPercent, 50)
	defPtr(&d.Preflight, true)
	def(&d.Settle, Duration(5*time.Minute))
	defPtr(&d.Strict, false)
	defPtr(&d.Rollout.ByVersion, true)
	defPtr(&d.Rollout.ReadinessGate, false)
	for i := range c.Services {
		s := &c.Services[i]
		def(&s.Service, s.Name)
		if s.ParentRefs == nil {
			s.ParentRefs = d.ParentRefs
		}
		if s.Hostnames == nil {
			s.Hostnames = d.Hostnames
		}
		def(&s.Expose, d.Expose)
		def(&s.Removal.Policy, d.Removal.Policy)
		def(&s.Removal.After, d.Removal.After)
		if s.MaxRemovalPercent == nil {
			s.MaxRemovalPercent = d.MaxRemovalPercent
		}
		if s.Preflight == nil {
			s.Preflight = d.Preflight
		}
		def(&s.Settle, d.Settle)
		def(&s.Timeouts.Request, d.Timeouts.Request)
		def(&s.Rollout.ByVersion, d.Rollout.ByVersion)
		def(&s.Rollout.ReadinessGate, d.Rollout.ReadinessGate)
		if s.Strict == nil {
			s.Strict = d.Strict
		}
		merged := map[string]string{}
		for k, v := range d.ParamPatterns {
			merged[k] = v
		}
		for k, v := range s.ParamPatterns {
			merged[k] = v
		}
		s.ParamPatterns = merged
		s.policyDefaults(*d)
		s.limits = len(c.RateLimits) > 0
		for j := range s.ExtraPaths {
			def(&s.ExtraPaths[j].Type, "PathPrefix")
			def(&s.ExtraPaths[j].Timeouts.Request, s.Timeouts.Request)
		}
	}
}

func def[T comparable](p *T, v T) {
	var zero T
	if *p == zero {
		*p = v
	}
}

func defPtr[T any](p **T, v T) {
	if *p == nil {
		*p = &v
	}
}

var (
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	hostname = regexp.MustCompile(`^(\*\.)?[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// The characters Gateway API accepts in Exact and PathPrefix values.
	pathChars = regexp.MustCompile(`^/(?:[-A-Za-z0-9/._~!$&'()*+,;=:@]|%[0-9a-fA-F]{2})*$`)
)

func (c *Config) validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	oneOf := func(where, v string, allowed ...string) {
		for _, a := range allowed {
			if v == a {
				return
			}
		}
		bad("%s: %q is not valid, use one of %s", where, v, strings.Join(allowed, ", "))
	}
	oneOf("mode", c.Mode, ModeEnforce, ModeObserve)
	if c.Interval.Std() < time.Second {
		bad("interval: must be at least 1s")
	}
	if len(c.Services) == 0 {
		bad("services: at least one service is required")
	}
	c.validateProviders(bad)
	seen := map[string]bool{}
	for i, s := range c.Services {
		at := fmt.Sprintf("services[%d]", i)
		if s.Name != "" {
			at = "service " + s.Name
		}
		if !dnsLabel.MatchString(s.Name) || len(s.Name) > 50 {
			bad("%s: name must be a lowercase DNS label of at most 50 characters", at)
		}
		if seen[s.Name] {
			bad("%s: duplicate name", at)
		}
		seen[s.Name] = true
		if !dnsLabel.MatchString(s.Namespace) || len(s.Namespace) > 63 {
			bad("%s: namespace is missing or invalid", at)
		}
		if !dnsLabel.MatchString(s.Service) || len(s.Service) > 63 {
			bad("%s: service is invalid", at)
		}
		if s.Port < 1 || s.Port > 65535 {
			bad("%s: port is missing or invalid", at)
		}
		switch {
		case (s.Spec.Path == "") == (s.Spec.URL == ""):
			bad("%s: set exactly one of spec.path and spec.url", at)
		case s.Spec.Path != "" && !strings.HasPrefix(s.Spec.Path, "/"):
			bad("%s: spec.path must start with /", at)
		case s.Spec.URL != "":
			u, err := url.Parse(s.Spec.URL)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				bad("%s: spec.url must be an http or https address", at)
			}
		}
		if len(s.ParentRefs) == 0 {
			bad("%s: parentRefs is required, here or in defaults", at)
		}
		for _, p := range s.ParentRefs {
			if p.Name == "" {
				bad("%s: parentRefs need a name", at)
			}
		}
		// A route without hostnames answers on every host of the gateway.
		if len(s.Hostnames) == 0 {
			bad("%s: hostnames is required, here or in defaults", at)
		}
		for _, h := range s.Hostnames {
			if !hostname.MatchString(h) {
				bad("%s: hostname %q is not valid", at, h)
			}
		}
		oneOf(at+": expose", s.Expose, ExposeMarked, ExposeAll)
		oneOf(at+": removal.policy", s.Removal.Policy, RemovalDrain, RemovalDelayed, RemovalImmediate, RemovalManual)
		if *s.Rollout.ReadinessGate && (!*s.Rollout.ByVersion || s.Spec.URL != "") {
			bad("%s: rollout.readinessGate needs rollout.byVersion and spec.path", at)
		}
		if *s.Rollout.ReadinessGate && c.Mode == ModeObserve {
			bad("%s: rollout.readinessGate needs mode enforce, or pods would wait forever", at)
		}
		if p := *s.MaxRemovalPercent; p < 0 || p > 100 {
			bad("%s: maxRemovalPercent must be between 0 and 100", at)
		}
		for name, kind := range s.ParamPatterns {
			if _, err := path.Match(name, ""); err != nil {
				bad("%s: paramPatterns %q is not a valid glob", at, name)
			}
			oneOf(fmt.Sprintf("%s: paramPatterns %q", at, name), kind, ParamKinds...)
		}
		for _, e := range s.Exclude {
			if err := checkExclude(e); err != nil {
				bad("%s: exclude %q: %w", at, e, err)
			}
		}
		c.validatePolicies(at, s, bad)
		limits := map[Limit]bool{}
		for _, e := range s.ExtraPaths {
			if r := e.Timeouts.Request; r != nil {
				limits[*r] = true
			}
			oneOf(at+": extraPaths type", e.Type, "Exact", "PathPrefix")
			if !pathChars.MatchString(e.Value) || strings.Contains(e.Value, "//") {
				bad("%s: extraPaths value %q is not a valid path", at, e.Value)
			}
		}
		// Each needs a rule of its own, and a route has 16.
		if len(limits) > 10 {
			bad("%s: at most 10 different timeouts are allowed in extraPaths", at)
		}
		if len(s.DenyPrefixes) > 16 {
			bad("%s: at most 16 denyPrefixes are allowed", at)
		}
		for _, p := range s.DenyPrefixes {
			if !pathChars.MatchString(p) || strings.Contains(p, "//") {
				bad("%s: denyPrefixes %q is not a valid path", at, p)
			}
			// Same prefix, same length: the gateway would have to pick one.
			for _, o := range c.Services {
				for _, e := range o.ExtraPaths {
					if e.Type == "PathPrefix" && SamePrefix(e.Value, p) && HostsOverlap(s.Hostnames, o.Hostnames) {
						bad("%s: denyPrefixes %q is also in the extraPaths of service %s", at, p, o.Name)
					}
				}
			}
		}
	}
	return errors.Join(errs...)
}

// SamePrefix ignores a trailing slash, as Gateway API does.
func SamePrefix(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

// HostsOverlap tells whether a request could match both lists.
func HostsOverlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if hostMatch(x, y) || hostMatch(y, x) {
				return true
			}
		}
	}
	return false
}

func hostMatch(pattern, host string) bool {
	if suffix, ok := strings.CutPrefix(pattern, "*"); ok {
		return strings.HasSuffix(host, suffix)
	}
	return pattern == host
}

func checkExclude(e string) error {
	if !strings.HasPrefix(e, "/") {
		return errors.New("must start with /")
	}
	segs := strings.Split(e[1:], "/")
	for i, s := range segs {
		switch {
		case s == "**" && i != len(segs)-1:
			return errors.New("** is allowed only at the end")
		case s == "*" || s == "**" || (strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")):
		case strings.ContainsAny(s, "*{}"):
			return errors.New("* must be a whole path segment")
		}
	}
	return nil
}
