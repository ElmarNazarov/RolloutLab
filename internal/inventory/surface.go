package inventory

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// SourceRoute is an HTTP route found in service source (RL-FR-04). Path is the literal path as
// written; compare routes with NormalizeRoutePath.
type SourceRoute struct {
	Method    string `json:"method"` // GET, POST, ... or ANY when the registration accepts every method
	Path      string `json:"path"`
	Framework string `json:"framework"` // fastapi | go-net/http | go-router | nestjs | express
	Ref       string `json:"ref"`       // path@commit:line
}

// SourceChannel is a message producer or consumer found in service source (RL-FR-04, RL-FR-16).
type SourceChannel struct {
	Channel   string `json:"channel"`
	Broker    string `json:"broker"`    // rabbitmq | kafka | nestjs (transport chosen at runtime)
	Direction string `json:"direction"` // produce | consume
	Ref       string `json:"ref"`
}

// Surface is the externally visible surface of one service version recovered from its source:
// routes, message producers and consumers. Dynamic lists registrations whose route or channel
// cannot be established statically (path@commit:line and a reason); they are never guessed.
type Surface struct {
	Routes   []SourceRoute   `json:"routes,omitempty"`
	Channels []SourceChannel `json:"channels,omitempty"`
	Dynamic  []string        `json:"dynamic,omitempty"`
}

// A literal or an identifier argument. Group 1/2/3: double-, single-quoted or backquoted literal;
// group 4: identifier (resolved through same-file string constants).
const argPat = "(?:\"([^\"\\\n]*)\"|'([^'\\\n]*)'|`([^`]*)`|([A-Za-z_][A-Za-z0-9_.]*))"

var (
	reConstStr = regexp.MustCompile(`(?m)(?:^|[\s(,;])(?:const\s+|var\s+|let\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*(?::=|=|:\s*string\s*=)\s*(?:"([^"\\\n]*)"|'([^'\\\n]*)')\s*(?:;|$|\n)`)

	// Go: net/http ServeMux (Go 1.22 method patterns) and chi/gin/echo style method helpers.
	reGoMux       = regexp.MustCompile(`\.(?:HandleFunc|Handle)\(\s*`)
	reGoMuxLit    = regexp.MustCompile(`^"([^"\\\n]*)"\s*,`)
	reGoRouterFns = regexp.MustCompile(`\.(Get|Post|Put|Patch|Delete|Head|Options|GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\(\s*"(/[^"\\\n]*)"\s*,`)

	// TypeScript/JavaScript: NestJS decorators and Express style registrations.
	reNestController = regexp.MustCompile(`@Controller\(\s*(?:'([^']*)'|"([^"]*)"|\{[^}]*?path\s*:\s*(?:'([^']*)'|"([^"]*)")[^}]*\})?\s*\)`)
	reNestRoute      = regexp.MustCompile(`@(Get|Post|Put|Patch|Delete|Head|Options|All)\(\s*([^)]*?)\s*\)`)
	reExpress        = regexp.MustCompile(`\b(?:app|router|server)\.(get|post|put|patch|delete|head|options|all)\(\s*(?:'(/[^']*)'|"(/[^"]*)")`)

	// Python: FastAPI/Starlette style decorators.
	reFastAPI      = regexp.MustCompile(`@[A-Za-z_][A-Za-z0-9_]*\.(get|post|put|patch|delete|head|options)\(\s*(?:"([^"]*)"|'([^']*)')`)
	reRouterPrefix = regexp.MustCompile(`APIRouter\([^)]*prefix\s*=`)

	// RabbitMQ (amqp091-go, streadway/amqp, amqplib, pika).
	reGoPublish  = regexp.MustCompile(`\.PublishWithContext\(\s*[^,()]+,\s*` + argPat + `\s*,\s*` + argPat + `\s*,`)
	reGoPublish0 = regexp.MustCompile(`\.Publish\(\s*` + argPat + `\s*,\s*` + argPat + `\s*,`)
	reGoConsume  = regexp.MustCompile(`\.Consume\(\s*` + argPat + `\s*,`)
	reGoConsumeC = regexp.MustCompile(`\.ConsumeWithContext\(\s*[^,()]+,\s*` + argPat + `\s*,`)
	reTSSendQ    = regexp.MustCompile(`\.sendToQueue\(\s*` + argPat + `\s*,`)
	reTSPublish  = regexp.MustCompile(`\.publish\(\s*` + argPat + `\s*,\s*` + argPat + `\s*,`)
	reTSConsume  = regexp.MustCompile(`\.consume\(\s*` + argPat + `\s*,`)
	rePyPublish  = regexp.MustCompile(`basic_publish\(([^)]*)\)`)
	rePyConsume  = regexp.MustCompile(`basic_consume\(([^)]*)\)`)
	rePyKw       = regexp.MustCompile(`\b(exchange|routing_key|queue)\s*=\s*` + argPat)
	rePyPos      = regexp.MustCompile(`^\s*` + argPat + `\s*(?:,|$)`)

	// Kafka (segmentio/kafka-go, confluent-kafka-go, kafkajs, kafka-python).
	reGoKafka     = regexp.MustCompile(`(?s)kafka\.(Writer|WriterConfig|NewWriter|ReaderConfig|NewReader)\b.{0,600}?\bTopic:\s*` + argPat)
	reGoSubscribe = regexp.MustCompile(`\.SubscribeTopics\(\s*\[\]string\{([^}]*)\}`)
	reTSKafkaSend = regexp.MustCompile(`(?s)\.send\(\s*\{.{0,200}?\btopic\s*:\s*` + argPat)
	reTSKafkaSub  = regexp.MustCompile(`(?s)\.subscribe\(\s*\{.{0,200}?\btopics?\s*:\s*(\[[^\]]*\]|` + argPat + `)`)
	rePyKafkaCons = regexp.MustCompile(`KafkaConsumer\(\s*` + argPat + `\s*[,)]`)
	rePyKafkaSend = regexp.MustCompile(`\.send\(\s*` + argPat + `\s*,`)
	// franz-go (kgo): consumer topic lists, record topics and the client's default produce topic.
	reKgoConsume   = regexp.MustCompile(`kgo\.ConsumeTopics\(([^)]*)\)`)
	reKgoRecord    = regexp.MustCompile(`(?s)kgo\.Record\{.{0,300}?\bTopic:\s*` + argPat)
	reKgoDefault   = regexp.MustCompile(`kgo\.DefaultProduceTopic\(\s*` + argPat + `\s*\)`)
	reArgOnly      = regexp.MustCompile(`^\s*` + argPat + `\s*$`)
	reListLiterals = regexp.MustCompile(`"([^"\\\n]*)"|'([^'\\\n]*)'`)

	// NestJS microservices (transport configured at runtime).
	reNestPattern = regexp.MustCompile(`@(?:EventPattern|MessagePattern)\(\s*` + argPat + `\s*[,)]`)
	reNestEmit    = regexp.MustCompile(`\b[A-Za-z0-9_]*[cC]lient\.(?:emit|send)\(\s*` + argPat + `\s*,`)

	httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true}
)

// lineIndex maps byte offsets to 1-based line numbers in O(log n) per lookup.
type lineIndex []int

func newLineIndex(src []byte) lineIndex {
	idx := lineIndex{}
	for i, c := range src {
		if c == '\n' {
			idx = append(idx, i)
		}
	}
	return idx
}

func (l lineIndex) line(off int) int { return sort.SearchInts(l, off) + 1 }

type fileScan struct {
	path, commit string
	src          []byte
	lines        lineIndex
	consts       map[string]string
	surface      *Surface
	dyn          []dynEntry
}

type dynEntry struct {
	off int
	msg string
}

func (f *fileScan) ref(off int) string {
	return fmt.Sprintf("%s@%s:%d", f.path, short(f.commit), f.lines.line(off))
}

func (f *fileScan) dynamic(off int, reason string) {
	f.dyn = append(f.dyn, dynEntry{off, f.ref(off) + " (" + reason + ")"})
}

// arg resolves the argPat groups starting at group g of a submatch index (mi over text): a
// literal (possibly empty) or a same-file string constant. ok is false for an unresolved name.
func (f *fileScan) arg(text string, mi []int, g int) (string, bool) {
	for i := g; i < g+3; i++ {
		if mi[2*i] >= 0 {
			return text[mi[2*i]:mi[2*i+1]], true
		}
	}
	if mi[2*(g+3)] >= 0 {
		v, ok := f.consts[text[mi[2*(g+3)]:mi[2*(g+3)+1]]]
		return v, ok
	}
	return "", false
}

func (f *fileScan) channel(off int, broker, dir, name string) {
	f.surface.Channels = append(f.surface.Channels, SourceChannel{Channel: name, Broker: broker, Direction: dir, Ref: f.ref(off)})
}

func (f *fileScan) route(off int, method, path, fw string) {
	f.surface.Routes = append(f.surface.Routes, SourceRoute{Method: method, Path: path, Framework: fw, Ref: f.ref(off)})
}

// ScanSurface recovers routes and message producers/consumers from service source files
// (RL-FR-04, RL-FR-10). It recognises FastAPI, Go net/http (and chi-style routers), NestJS and
// Express routes; RabbitMQ (amqp091-go, amqplib, pika), Kafka (kafka-go, franz-go,
// confluent-kafka-go, kafkajs, kafka-python) and NestJS microservice patterns. Messaging calls count only in files
// that import a messaging client. Every fact carries path@commit:line provenance; registrations
// whose route or channel is not a literal (or a same-file string constant) are Dynamic.
func ScanSurface(files map[string][]byte, commit string) Surface {
	var s Surface
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		ext := p[strings.LastIndexByte(p, '.')+1:]
		if !strings.Contains(p, ".") {
			continue
		}
		f := &fileScan{path: p, commit: commit, src: files[p], surface: &s}
		switch ext {
		case "go", "ts", "js", "mjs", "cjs", "py":
		default:
			continue
		}
		f.lines = newLineIndex(f.src)
		f.consts = map[string]string{}
		text := string(f.src)
		for _, m := range reConstStr.FindAllStringSubmatch(text, -1) {
			f.consts[m[1]] = m[2] + m[3]
		}
		switch ext {
		case "go":
			f.goRoutes(text)
		case "py":
			f.pyRoutes(text)
		default:
			f.tsRoutes(text)
		}
		f.messaging(text, ext)
		sort.SliceStable(f.dyn, func(i, j int) bool { return f.dyn[i].off < f.dyn[j].off })
		for _, d := range f.dyn {
			s.Dynamic = append(s.Dynamic, d.msg)
		}
	}
	return s
}

func (f *fileScan) goRoutes(text string) {
	for _, loc := range reGoMux.FindAllStringIndex(text, -1) {
		rest := text[loc[1]:]
		m := reGoMuxLit.FindStringSubmatch(rest)
		if m == nil {
			f.dynamic(loc[0], "route pattern is not a literal")
			continue
		}
		pat := strings.TrimSpace(m[1])
		method, path := "ANY", pat
		if i := strings.IndexByte(pat, ' '); i > 0 && httpMethods[pat[:i]] {
			method, path = pat[:i], strings.TrimSpace(pat[i+1:])
		}
		if !strings.HasPrefix(path, "/") {
			f.dynamic(loc[0], "route pattern with a host is not modelled")
			continue
		}
		f.route(loc[0], method, path, "go-net/http")
	}
	for _, m := range reGoRouterFns.FindAllStringSubmatchIndex(text, -1) {
		f.route(m[0], strings.ToUpper(text[m[2]:m[3]]), text[m[4]:m[5]], "go-router")
	}
}

func (f *fileScan) pyRoutes(text string) {
	for _, m := range reFastAPI.FindAllStringSubmatchIndex(text, -1) {
		path := ""
		if m[4] >= 0 {
			path = text[m[4]:m[5]]
		} else {
			path = text[m[6]:m[7]]
		}
		f.route(m[0], strings.ToUpper(text[m[2]:m[3]]), path, "fastapi")
	}
	for _, loc := range reRouterPrefix.FindAllStringIndex(text, -1) {
		f.dynamic(loc[0], "APIRouter router prefix is not resolved; route paths of this router are partial")
	}
}

func (f *fileScan) tsRoutes(text string) {
	ctrls := reNestController.FindAllStringSubmatchIndex(text, -1)
	for _, m := range reNestRoute.FindAllStringSubmatchIndex(text, -1) {
		prefix, found := "", false
		for _, c := range ctrls {
			if c[0] > m[0] {
				break
			}
			found = true
			prefix = ""
			for g := 2; g < 10; g += 2 {
				if c[g] >= 0 {
					prefix = text[c[g]:c[g+1]]
				}
			}
		}
		if !found {
			continue // a decorator named like a route outside any controller
		}
		arg := strings.TrimSpace(text[m[4]:m[5]])
		var sub string
		switch {
		case arg == "":
		case len(arg) >= 2 && (arg[0] == '\'' || arg[0] == '"') && arg[len(arg)-1] == arg[0] && !strings.ContainsAny(arg[1:len(arg)-1], "'\""):
			sub = arg[1 : len(arg)-1]
		default:
			if v, ok := f.consts[arg]; ok {
				sub = v
			} else {
				f.dynamic(m[0], "route path is not a literal")
				continue
			}
		}
		method := strings.ToUpper(text[m[2]:m[3]])
		if method == "ALL" {
			method = "ANY"
		}
		f.route(m[0], method, joinRoute(prefix, sub), "nestjs")
	}
	for _, m := range reExpress.FindAllStringSubmatchIndex(text, -1) {
		path := ""
		if m[4] >= 0 {
			path = text[m[4]:m[5]]
		} else {
			path = text[m[6]:m[7]]
		}
		method := strings.ToUpper(text[m[2]:m[3]])
		if method == "ALL" {
			method = "ANY"
		}
		f.route(m[0], method, path, "express")
	}
}

func joinRoute(parts ...string) string {
	var segs []string
	for _, p := range parts {
		for _, s := range strings.Split(p, "/") {
			if s != "" {
				segs = append(segs, s)
			}
		}
	}
	return "/" + strings.Join(segs, "/")
}

func (f *fileScan) messaging(text, ext string) {
	amqp := strings.Contains(text, "amqp") || (ext == "py" && strings.Contains(text, "pika"))
	kafka := strings.Contains(text, "kafka") || strings.Contains(text, "Kafka") || strings.Contains(text, "franz-go")
	nest := strings.Contains(text, "@nestjs/microservices")
	one := func(re *regexp.Regexp, g int, broker, dir string) {
		for _, mi := range re.FindAllStringSubmatchIndex(text, -1) {
			if name, ok := f.arg(text, mi, g); ok && name != "" {
				f.channel(mi[0], broker, dir, name)
			} else {
				f.dynamic(mi[0], dir+" "+broker+" channel name is not a literal")
			}
		}
	}
	exchangeKey := func(re *regexp.Regexp) {
		for _, mi := range re.FindAllStringSubmatchIndex(text, -1) {
			ex, okE := f.arg(text, mi, 1)
			key, okK := f.arg(text, mi, 5)
			switch {
			case !okE || !okK || key == "" && ex == "":
				f.dynamic(mi[0], "produce rabbitmq exchange or routing key is not a literal")
			case ex == "":
				f.channel(mi[0], "rabbitmq", "produce", key)
			default:
				// RL-FR-16: only the default exchange is modelled; topic/fanout routing is not.
				f.channel(mi[0], "rabbitmq", "produce", key)
				f.dynamic(mi[0], "exchange "+ex+": routing through a non-default exchange is not modelled")
			}
		}
	}
	switch ext {
	case "go":
		if amqp {
			exchangeKey(reGoPublish)
			exchangeKey(reGoPublish0)
			one(reGoConsume, 1, "rabbitmq", "consume")
			one(reGoConsumeC, 1, "rabbitmq", "consume")
		}
		if kafka {
			for _, mi := range reGoKafka.FindAllStringSubmatchIndex(text, -1) {
				m := subs(text, mi)
				dir := "consume"
				if strings.Contains(m[1], "Writer") {
					dir = "produce"
				}
				if name, ok := f.arg(text, mi, 2); ok && name != "" {
					f.channel(mi[0], "kafka", dir, name)
				} else {
					f.dynamic(mi[0], dir+" kafka topic is not a literal")
				}
			}
			for _, mi := range reGoSubscribe.FindAllStringSubmatchIndex(text, -1) {
				for _, l := range reListLiterals.FindAllStringSubmatch(text[mi[2]:mi[3]], -1) {
					f.channel(mi[0], "kafka", "consume", l[1]+l[2])
				}
			}
			for _, mi := range reKgoConsume.FindAllStringSubmatchIndex(text, -1) {
				list := text[mi[2]:mi[3]]
				for _, a := range strings.Split(list, ",") {
					if strings.TrimSpace(a) == "" {
						continue
					}
					am := reArgOnly.FindStringSubmatchIndex(a)
					if am == nil {
						f.dynamic(mi[0], "consume kafka topic is not a literal")
						continue
					}
					if name, ok := f.arg(a, am, 1); ok && name != "" {
						f.channel(mi[0], "kafka", "consume", name)
					} else {
						f.dynamic(mi[0], "consume kafka topic is not a literal")
					}
				}
			}
			one(reKgoRecord, 1, "kafka", "produce")
			one(reKgoDefault, 1, "kafka", "produce")
		}
	case "py":
		if amqp {
			for _, re := range []*regexp.Regexp{rePyPublish, rePyConsume} {
				for _, mi := range re.FindAllStringSubmatchIndex(text, -1) {
					args := text[mi[2]:mi[3]]
					kw := map[string]string{}
					okAll := true
					for _, k := range rePyKw.FindAllStringSubmatchIndex(args, -1) {
						v, ok := f.arg(args, k, 2)
						okAll = okAll && ok
						kw[args[k[2]:k[3]]] = v
					}
					if re == rePyPublish {
						key, hasKey := kw["routing_key"]
						switch {
						case !okAll || !hasKey || key == "":
							f.dynamic(mi[0], "produce rabbitmq exchange or routing key is not a literal")
						default:
							f.channel(mi[0], "rabbitmq", "produce", key)
							if ex := kw["exchange"]; ex != "" {
								f.dynamic(mi[0], "exchange "+ex+": routing through a non-default exchange is not modelled")
							}
						}
						continue
					}
					q, hasQ := kw["queue"]
					if !hasQ {
						if pm := rePyPos.FindStringSubmatchIndex(args); pm != nil {
							q, hasQ = f.arg(args, pm, 1)
						}
					}
					if okAll && hasQ && q != "" {
						f.channel(mi[0], "rabbitmq", "consume", q)
					} else {
						f.dynamic(mi[0], "consume rabbitmq channel name is not a literal")
					}
				}
			}
		}
		if kafka {
			one(rePyKafkaCons, 1, "kafka", "consume")
			one(rePyKafkaSend, 1, "kafka", "produce")
		}
	default:
		if amqp {
			one(reTSSendQ, 1, "rabbitmq", "produce")
			exchangeKey(reTSPublish)
			one(reTSConsume, 1, "rabbitmq", "consume")
		}
		if kafka {
			one(reTSKafkaSend, 1, "kafka", "produce")
			for _, mi := range reTSKafkaSub.FindAllStringSubmatchIndex(text, -1) {
				m := subs(text, mi)
				if strings.HasPrefix(m[1], "[") {
					for _, l := range reListLiterals.FindAllStringSubmatch(m[1], -1) {
						f.channel(mi[0], "kafka", "consume", l[1]+l[2])
					}
					continue
				}
				if name, ok := f.arg(text, mi, 2); ok && name != "" {
					f.channel(mi[0], "kafka", "consume", name)
				} else {
					f.dynamic(mi[0], "consume kafka topic is not a literal")
				}
			}
		}
		if nest {
			one(reNestPattern, 1, "nestjs", "consume")
			one(reNestEmit, 1, "nestjs", "produce")
		}
	}
}

// subs turns submatch indexes into strings ("" for a group that did not participate).
func subs(text string, mi []int) []string {
	out := make([]string, len(mi)/2)
	for i := range out {
		if mi[2*i] >= 0 {
			out[i] = text[mi[2*i]:mi[2*i+1]]
		}
	}
	return out
}

var reRouteParam = regexp.MustCompile(`^(?:\{[^}]*\}|:[A-Za-z_][A-Za-z0-9_]*\??)$`)

// NormalizeRoutePath makes route paths from different frameworks comparable: parameter segments
// ({id}, {order_id}, :id, {rest...}) become {}, and a trailing slash is dropped.
func NormalizeRoutePath(p string) string {
	var segs []string
	for _, s := range strings.Split(p, "/") {
		if s == "" {
			continue
		}
		if reRouteParam.MatchString(s) {
			s = "{}"
		}
		segs = append(segs, s)
	}
	return "/" + strings.Join(segs, "/")
}
