package steps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// Config is where the scenarios run.
type Config struct {
	PanelURL      string
	AdminUser     string
	AdminPassword string
	// SynthAgent is the built apps/node/cmd/synth-agent.
	SynthAgent string
	// LocalSub runs in the same network namespace and on the same clock as the runner.
	LocalSub bool
	Paired   bool
}

// ConfigFromEnv reads PANEL_URL, PANEL_ADMIN_USER, PANEL_ADMIN_PASSWORD and
// SYNTH_AGENT. ok is false when PANEL_URL is not set: there is no panel to ask.
func ConfigFromEnv() (Config, bool, error) {
	c := Config{
		PanelURL:      strings.TrimRight(os.Getenv("PANEL_URL"), "/"),
		AdminUser:     os.Getenv("PANEL_ADMIN_USER"),
		AdminPassword: os.Getenv("PANEL_ADMIN_PASSWORD"),
		SynthAgent:    os.Getenv("SYNTH_AGENT"),
		Paired:        os.Getenv("FEATURES_PAIRED") == "1",
		LocalSub:      os.Getenv("FEATURES_LOCAL_SUB") == "1",
	}
	if c.PanelURL == "" {
		return c, false, nil
	}
	var missing []string
	for name, v := range map[string]string{
		"PANEL_ADMIN_USER": c.AdminUser, "PANEL_ADMIN_PASSWORD": c.AdminPassword, "SYNTH_AGENT": c.SynthAgent,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return c, true, fmt.Errorf("PANEL_URL is set, these are not: %s", strings.Join(missing, ", "))
	}
	return c, true, nil
}

// gib is the panel's gigabyte in bytes. The synth node hands over whole GiB, which
// covers a limit in either reading of «ГБ».
const gib = int64(1) << 30

// world is one scenario: its names, ids and processes. Names in the feature are
// short ("de-1"); on the panel they carry the scenario's suffix, so runs on one
// database do not collide.
type world struct {
	cfg     Config
	suffix  string
	dir     string
	p       *panel
	login   answer
	profile map[string]string
	nodes   map[string]*nodeState
	hosts   map[string]string
	squads  map[string]string
	users   map[string]*userState
	ports   *portPool
	// batch is the users a step named together, for «these users».
	batch          []string
	waitForFixture bool
}

type nodeState struct {
	id    string
	name  string
	agent *agent
}

type userState struct {
	id, name, token string
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// clientAddress is a public address of the scenario's own: TEST-NET space is
// not routable, and the trap would not ban it, but the limits count it apart.
func clientAddress() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return fmt.Sprintf("45.%d.%d.%d", 40+int(b[0])%150, b[1], 1+int(b[0])%250)
}

func (w *world) name(short string) string { return latin(short) + "-" + w.suffix }

// latin spells a Russian name of the scenario in Latin letters: the panel takes
// only letters a-z, digits, space, underscore and hyphen in a squad's name.
func latin(s string) string {
	table := map[rune]string{
		'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "yo", 'ж': "zh", 'з': "z", 'и': "i",
		'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t",
		'у': "u", 'ф': "f", 'х': "h", 'ц': "ts", 'ч': "ch", 'ш': "sh", 'щ': "sch", 'ъ': "", 'ы': "y", 'ь': "",
		'э': "e", 'ю': "yu", 'я': "ya",
	}
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if l, ok := table[r]; ok {
			b.WriteString(l)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Paired runs use fresh databases. Match corresponding objects without
// copying generated IDs or credentials. Outline rows share a name but
// have different expanded steps.
func pairedSuffix(s *godog.Scenario) string {
	parts := []string{s.Uri, s.Name}
	for _, step := range s.Steps {
		parts = append(parts, step.Text)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:6])
}

// Scenario binds the language to one scenario's world.
func Scenario(cfg Config) func(*godog.ScenarioContext) {
	ports := newPortPool()
	return func(sc *godog.ScenarioContext) {
		w := &world{
			cfg:     cfg,
			ports:   ports,
			profile: map[string]string{},
			nodes:   map[string]*nodeState{},
			hosts:   map[string]string{},
			squads:  map[string]string{},
			users:   map[string]*userState{},
		}
		sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
			if cfg.Paired {
				w.suffix = pairedSuffix(scenario)
			} else {
				w.suffix = randomHex(3)
			}
			dir, err := os.MkdirTemp("", "iceslab-features-")
			if err != nil {
				return ctx, fmt.Errorf("scenario dir: %w", err)
			}
			w.dir = dir
			w.p = &panel{
				base:         cfg.PanelURL,
				client:       &http.Client{Timeout: 30 * time.Second},
				forwardedFor: clientAddress(),
			}
			return ctx, nil
		})
		sc.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
			for _, n := range w.nodes {
				n.agent.stop()
			}
			_ = os.RemoveAll(w.dir)
			return ctx, nil
		})

		// Вход
		sc.Step(`^оператор входит со своим паролем$`, w.signInWith(func() string { return cfg.AdminPassword }))
		sc.Step(`^оператор входит с паролем "([^"]*)"$`, func(ctx context.Context, password string) error {
			return w.signInWith(func() string { return password })(ctx)
		})
		sc.Step(`^вход принят$`, w.signInAccepted)
		sc.Step(`^вход отказан словами "([^"]*)" и кодом "([^"]*)"$`, w.signInRefused)

		// Флот, Каталог, Подписчики
		sc.Step(`^нода "([^"]*)"$`, func(ctx context.Context, n string) error { return w.node(ctx, n, 0) })
		sc.Step(`^нода "([^"]*)", которая отдаёт за опрос (\d+) ГБ расхода на юзера$`, func(ctx context.Context, n string, gb int64) error {
			return w.node(ctx, n, gb*gib)
		})
		sc.Step(`^хост "([^"]*)" профиля "([^"]*)" на ноде "([^"]*)"$`, w.host)
		sc.Step(`^сквад "([^"]*)" профиля "([^"]*)" с хостом "([^"]*)"$`, w.squad)
		sc.Step(`^юзер "([^"]*)" в скваде "([^"]*)"$`, func(ctx context.Context, u, s string) error { return w.user(ctx, u, s, 0) })
		sc.Step(`^юзер "([^"]*)" в скваде "([^"]*)" с лимитом (\d+) ГБ$`, w.user)
		sc.Step(`^ноды на связи$`, w.nodesOnline)
		sc.Step(`^нода "([^"]*)" отдала расход "([^"]*)"$`, w.usageHandedOver)
		sc.Step(`^нода "([^"]*)" отдала расход "([^"]*)" после повторного добавления$`, w.usageAfterRestore)
		sc.Step(`^статус "([^"]*)" "([^"]*)"$`, w.statusIs)
		sc.Step(`^"([^"]*)" нет в ростере ноды "([^"]*)"$`, w.notOnNode)
		sc.Step(`^в подписке "([^"]*)" есть хост "([^"]*)"$`, func(ctx context.Context, u, h string) error {
			return w.subscriptionHasHost(ctx, u, h, true)
		})
		sc.Step(`^в подписке "([^"]*)" нет хоста "([^"]*)"$`, func(ctx context.Context, u, h string) error {
			return w.subscriptionHasHost(ctx, u, h, false)
		})
		sc.Step(`^подписка "([^"]*)" отказывает словами "([^"]*)" и причиной "([^"]*)"$`, w.subscriptionRefuses)

		w.deliverySteps(sc)
		w.formatSteps(sc)
	}
}

func (w *world) signInWith(password func() string) func(context.Context) error {
	return func(ctx context.Context) error {
		a, err := w.p.do(ctx, http.MethodPost, "/api/auth/login",
			map[string]string{"username": w.cfg.AdminUser, "password": password()}, nil)
		w.login = a
		return err
	}
}

func (w *world) signInAccepted() error {
	var out struct {
		Token string `json:"token"`
	}
	if w.login.status != http.StatusOK {
		return fmt.Errorf("login: %d %.300s", w.login.status, w.login.body)
	}
	if err := w.login.decode(&out); err != nil {
		return err
	}
	if out.Token == "" {
		return errors.New("login answered no token")
	}
	return nil
}

func (w *world) signInRefused(message, code string) error {
	var out struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if w.login.status != http.StatusUnauthorized {
		return fmt.Errorf("login: %d, want 401 (%.300s)", w.login.status, w.login.body)
	}
	if err := w.login.decode(&out); err != nil {
		return err
	}
	if out.Error != code || out.Message != message {
		return fmt.Errorf("refused with %q %q", out.Error, out.Message)
	}
	return nil
}

func (w *world) operator(ctx context.Context) error {
	if w.p.token != "" {
		return nil
	}
	return w.p.signIn(ctx, w.cfg.AdminUser, w.cfg.AdminPassword)
}

func (w *world) node(ctx context.Context, short string, bytesPerPoll int64) error {
	if err := w.operator(ctx); err != nil {
		return err
	}
	port, err := w.ports.reserve()
	if err != nil {
		return err
	}
	var out struct {
		ID      string `json:"id"`
		Payload string `json:"payload"`
	}
	name := w.name(short)
	if err := w.p.must(ctx, http.MethodPost, "/api/nodes", map[string]any{
		"name": name, "address": fmt.Sprintf("127.0.0.1:%d", port), "intendedEngines": []string{"xray"}, "countryCode": "DE",
	}, &out); err != nil {
		return err
	}
	if out.Payload == "" {
		return fmt.Errorf("node %s: the panel answered no payload", name)
	}
	a, err := startAgent(w.cfg.SynthAgent, w.dir, name, port, out.Payload, bytesPerPoll)
	if err != nil {
		return err
	}
	w.nodes[short] = &nodeState{id: out.ID, name: name, agent: a}
	return nil
}

func (w *world) profileID(ctx context.Context, short string) (string, error) {
	if id, ok := w.profile[short]; ok {
		return id, nil
	}
	if short != "xray" {
		return "", fmt.Errorf("profile %q: only xray is in the language so far", short)
	}
	var keys struct {
		PrivateKey string `json:"privateKey"`
		PublicKey  string `json:"publicKey"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/profiles/generate-keypair?protocol=xray", nil, &keys); err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/profiles", map[string]any{
		"name": w.name(short), "protocol": "xray",
		"config": map[string]any{
			"subprotocol": "vless", "security": "reality", "network": "raw", "flow": "xtls-rprx-vision",
			"realityDest": "www.cloudflare.com:443", "realityServerNames": []string{"www.cloudflare.com"},
			"realityShortIds": []string{randomHex(4)}, "realityPrivateKey": keys.PrivateKey, "realityPublicKey": keys.PublicKey,
		},
	}, &out); err != nil {
		return "", err
	}
	w.profile[short] = out.ID
	return out.ID, nil
}

func (w *world) host(ctx context.Context, short, profile, node string) error {
	n, ok := w.nodes[node]
	if !ok {
		return fmt.Errorf("no node %q in this scenario", node)
	}
	pid, err := w.profileID(ctx, profile)
	if err != nil {
		return err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/hosts", map[string]any{
		"profileId": pid, "nodeId": n.id, "port": 443, "remark": w.name(short),
	}, &out); err != nil {
		return err
	}
	w.hosts[short] = out.ID
	return nil
}

func (w *world) squad(ctx context.Context, short, profile, host string) error {
	pid, err := w.profileID(ctx, profile)
	if err != nil {
		return err
	}
	hid, ok := w.hosts[host]
	if !ok {
		return fmt.Errorf("no host %q in this scenario", host)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/squads", map[string]any{
		"name": w.name(short), "profileIds": []string{pid}, "hostIds": []string{hid},
	}, &out); err != nil {
		return err
	}
	w.squads[short] = out.ID
	return nil
}

func (w *world) user(ctx context.Context, short, squad string, limitGB int64) error {
	sid, ok := w.squads[squad]
	if !ok {
		return fmt.Errorf("no squad %q in this scenario", squad)
	}
	body := map[string]any{"username": w.name(short), "groupIds": []string{sid}}
	if limitGB > 0 {
		body["trafficLimitGb"] = limitGB
	}
	var out struct {
		ID                string `json:"id"`
		SubscriptionToken string `json:"subscriptionToken"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/users", body, &out); err != nil {
		return err
	}
	w.users[short] = &userState{id: out.ID, name: w.name(short), token: out.SubscriptionToken}
	return nil
}

func (w *world) nodesOnline(ctx context.Context) error {
	for short, n := range w.nodes {
		err := eventually(ctx, 120*time.Second, func() error {
			var out struct {
				Status string `json:"status"`
			}
			if err := w.p.must(ctx, http.MethodGet, "/api/nodes/"+n.id, nil, &out); err != nil {
				return err
			}
			if out.Status != "online" {
				return fmt.Errorf("node %s is %q", short, out.Status)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *world) userAndNode(user, node string) (*userState, *nodeState, error) {
	u, ok := w.users[user]
	if !ok {
		return nil, nil, fmt.Errorf("no user %q in this scenario", user)
	}
	n, ok := w.nodes[node]
	if !ok {
		return nil, nil, fmt.Errorf("no node %q in this scenario", node)
	}
	return u, n, nil
}

func (w *world) usageHandedOver(ctx context.Context, node, user string) error {
	u, n, err := w.userAndNode(user, node)
	if err != nil {
		return err
	}
	return eventually(ctx, 150*time.Second, func() error {
		ok, err := n.agent.statsAfterAdd(u.id, u.name)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the panel has not polled %s for %s's traffic yet", node, user)
		}
		return nil
	})
}

func (w *world) usageAfterRestore(ctx context.Context, node, user string) error {
	u, n, err := w.userAndNode(user, node)
	if err != nil {
		return err
	}
	return eventually(ctx, 150*time.Second, func() error {
		events, err := n.agent.eventsSoFar()
		if err != nil {
			return err
		}
		if !restoredAndPolled(events, u.id, u.name) {
			return fmt.Errorf("waiting for readmission and a new poll on %s", node)
		}
		return nil
	})
}

func statusWord(word string) (string, error) {
	switch word {
	case "активен":
		return "active", nil
	case "выключен":
		return "disabled", nil
	case "истёк":
		return "expired", nil
	case "лимит":
		return "limited", nil
	}
	return "", fmt.Errorf("status %q is not a word of the panel", word)
}

func (w *world) statusIs(ctx context.Context, user, word string) error {
	want, err := statusWord(word)
	if err != nil {
		return err
	}
	u, ok := w.users[user]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", user)
	}
	return eventually(ctx, 120*time.Second, func() error {
		var out struct {
			Status string `json:"status"`
		}
		if err := w.p.must(ctx, http.MethodGet, "/api/users/"+u.id, nil, &out); err != nil {
			return err
		}
		if out.Status != want {
			return fmt.Errorf("%s is %q", user, out.Status)
		}
		return nil
	})
}

func (w *world) notOnNode(ctx context.Context, user, node string) error {
	u, n, err := w.userAndNode(user, node)
	if err != nil {
		return err
	}
	return eventually(ctx, 90*time.Second, func() error {
		seen, on, err := n.agent.onCore(u.id, u.name)
		if err != nil {
			return err
		}
		switch {
		case !seen:
			return fmt.Errorf("%s never reached node %s, so its leaving proves nothing", user, node)
		case on:
			return fmt.Errorf("%s is still on node %s", user, node)
		}
		return nil
	})
}

// clientAgent asks as a client app does, not as a browser, so the answer is the
// subscription and not the page.
const clientAgent = "v2rayN/7.0"

func (w *world) subscription(ctx context.Context, user string) (answer, error) {
	u, ok := w.users[user]
	if !ok {
		return answer{}, fmt.Errorf("no user %q in this scenario", user)
	}
	// format=plain: the base64 list of links, one per host, each named by its remark.
	return w.p.do(ctx, http.MethodGet, "/sub/"+u.token+"?format=plain", nil, map[string]string{"User-Agent": clientAgent})
}

// subscriptionText is the answer as text: a base64 list of links is decoded, a
// client's JSON or YAML is taken as it is. Each format carries the host's name
// (remark, tag or name), which is all these steps look for.
func subscriptionText(body []byte) string {
	text := strings.TrimSpace(string(body))
	if raw, err := base64.StdEncoding.DecodeString(text); err == nil {
		text = string(raw)
	}
	if unescaped, err := url.PathUnescape(text); err == nil {
		text = unescaped
	}
	return text
}

func (w *world) subscriptionHasHost(ctx context.Context, user, host string, want bool) error {
	name := w.name(host)
	return eventually(ctx, 60*time.Second, func() error {
		a, err := w.subscription(ctx, user)
		if err != nil {
			return err
		}
		if a.status != http.StatusOK {
			return fmt.Errorf("subscription: %d %.300s", a.status, a.body)
		}
		if has := strings.Contains(subscriptionText(a.body), name); has != want {
			return fmt.Errorf("host %s in %s's subscription: %v, want %v (answer %.300q)", host, user, has, want, a.body)
		}
		return nil
	})
}

func (w *world) subscriptionRefuses(ctx context.Context, user, message, reason string) error {
	return eventually(ctx, 60*time.Second, func() error {
		a, err := w.subscription(ctx, user)
		if err != nil {
			return err
		}
		var out struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Reason  string `json:"reason"`
		}
		if a.status != http.StatusForbidden {
			return fmt.Errorf("subscription: %d, want 403 (%.200s)", a.status, a.body)
		}
		if err := a.decode(&out); err != nil {
			return err
		}
		if out.Message != message || out.Reason != reason {
			return fmt.Errorf("refused with %q, reason %q", out.Message, out.Reason)
		}
		return nil
	})
}
