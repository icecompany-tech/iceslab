package steps

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// deliverySteps are the words of the subscription's refusals (subscription.md,
// «Отказы»).
func (w *world) deliverySteps(sc *godog.ScenarioContext) {
	sc.Step(`^юзер "([^"]*)"$`, func(ctx context.Context, u string) error { return w.userInAll(ctx, u) })
	sc.Step(`^юзеры (.+)$`, w.usersInAll)
	sc.Step(`^подписка "([^"]*)" с запросом "([^"]*)" отказывает: HTTP (\d+), код "([^"]*)", слова "(.*)"$`,
		func(ctx context.Context, u, query string, status int, code, words string) error {
			return w.refusal(ctx, u, query, "", status, code, words)
		})
	sc.Step(`^подписка "([^"]*)" с устройства "([^"]*)" отказывает: HTTP (\d+), код "([^"]*)", слова "(.*)"$`,
		func(ctx context.Context, u, device string, status int, code, words string) error {
			return w.refusal(ctx, u, "", device, status, code, words)
		})
	sc.Step(`^подписка по токену, которого нет, отказывает: HTTP (\d+), код "([^"]*)", слова "(.*)"$`, w.unknownTokenRefused)
	sc.Step(`^юзер "([^"]*)" выключен$`, func(ctx context.Context, u string) error {
		return w.changeUser(ctx, u, map[string]any{"status": "disabled"})
	})
	sc.Step(`^юзер "([^"]*)" снова включён$`, func(ctx context.Context, u string) error {
		return w.changeUser(ctx, u, map[string]any{"status": "active"})
	})
	sc.Step(`^срок юзера "([^"]*)" вышел$`, func(ctx context.Context, u string) error {
		return w.changeUser(ctx, u, map[string]any{"expireAt": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)})
	})
	sc.Step(`^у юзера "([^"]*)" лимит устройств (\d+)$`, func(ctx context.Context, u string, limit int) error {
		return w.changeUser(ctx, u, map[string]any{"hwidDeviceLimit": limit})
	})
	sc.Step(`^ссылка юзера "([^"]*)" отозвана$`, w.revoke)
	sc.Step(`^подписку "([^"]*)" забрало устройство "([^"]*)"$`, w.fetchedBy)
	sc.Step(`^с одного адреса каждую из этих подписок запросили (\d+) раз$`, w.fetchEach)
	sc.Step(`^следующий запрос подписки "([^"]*)" с этого адреса отказывает: HTTP (\d+), код "([^"]*)", слова "(.*)"$`,
		func(ctx context.Context, u string, status int, code, words string) error {
			return w.refusal(ctx, u, "", "", status, code, words)
		})
}

func (w *world) userInAll(ctx context.Context, short string) error {
	if err := w.operator(ctx); err != nil {
		return err
	}
	var out struct {
		ID                string `json:"id"`
		SubscriptionToken string `json:"subscriptionToken"`
	}
	if err := w.p.must(ctx, http.MethodPost, "/api/users", map[string]any{"username": w.name(short)}, &out); err != nil {
		return err
	}
	w.users[short] = &userState{id: out.ID, name: w.name(short), token: out.SubscriptionToken}
	w.batch = append(w.batch, short)
	w.waitForFixture = w.cfg.LocalSub
	return nil
}

var quoted = regexp.MustCompile(`"([^"]*)"`)

// usersInAll takes a list of quoted names and remembers them as "these users".
func (w *world) usersInAll(ctx context.Context, list string) error {
	names := quoted.FindAllStringSubmatch(list, -1)
	if len(names) == 0 {
		return fmt.Errorf("no names in %q", list)
	}
	w.batch = nil
	for _, n := range names {
		if err := w.userInAll(ctx, n[1]); err != nil {
			return err
		}
	}
	return nil
}

func (w *world) changeUser(ctx context.Context, short string, body map[string]any) error {
	u, ok := w.users[short]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", short)
	}
	return w.p.must(ctx, http.MethodPut, "/api/users/"+u.id, body, nil)
}

func (w *world) revoke(ctx context.Context, short string) error {
	u, ok := w.users[short]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", short)
	}
	return w.p.must(ctx, http.MethodPost, "/api/users/"+u.id+"/revoke", map[string]any{}, nil)
}

// fetch asks for a subscription once, the way a client does; a 429 is an answer
// here, not something to wait out.
func (w *world) fetch(ctx context.Context, token, query, device string) (answer, error) {
	if w.waitForFixture {
		// All fixture writes have returned. Wait for a DB read started after
		// them, without spending the scenario's IP or token request budget.
		if err := w.waitForSnapshot(ctx, time.Now()); err != nil {
			return answer{}, err
		}
		w.waitForFixture = false
	}
	headers := map[string]string{"User-Agent": clientAgent}
	if device != "" {
		headers["X-Hwid"] = device
	}
	return w.p.once(ctx, http.MethodGet, "/sub/"+token+query, nil, headers)
}

func (w *world) waitForSnapshot(ctx context.Context, after time.Time) error {
	// A proof dates from the start of the long poll, up to 25s before
	// delivery. A new build can establish freshness sooner. If builtAt
	// rounds down to the same second, wait for the next confirmation.
	const timeout = 35 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	health := panel{base: "http://127.0.0.1:3100", client: w.p.client}
	return eventually(ctx, timeout, func() error {
		var live struct {
			BuiltAt   time.Time `json:"builtAt"`
			CheckedAt time.Time `json:"checkedAt"`
		}
		if err := health.must(ctx, http.MethodGet, "/-/live", nil, &live); err != nil {
			return err
		}
		if !live.BuiltAt.After(after) && !live.CheckedAt.After(after) {
			return fmt.Errorf("subscription snapshot predates the fixture")
		}
		return nil
	})
}

func (w *world) fetchedBy(ctx context.Context, short, device string) error {
	u, ok := w.users[short]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", short)
	}
	a, err := w.fetch(ctx, u.token, "?format=plain", device)
	if err != nil {
		return err
	}
	if a.status != http.StatusOK {
		return fmt.Errorf("device %s: %d %.300s", device, a.status, a.body)
	}
	return nil
}

func (w *world) fetchEach(ctx context.Context, times int) error {
	if len(w.batch) == 0 {
		return fmt.Errorf("no users named before")
	}
	for _, short := range w.batch {
		u := w.users[short]
		for i := range times {
			a, err := w.fetch(ctx, u.token, "?format=plain", "")
			if err != nil {
				return err
			}
			if a.status != http.StatusOK {
				return fmt.Errorf("%s, request %d: %d %.300s", short, i+1, a.status, a.body)
			}
		}
	}
	return nil
}

type refusalBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func checkRefusal(a answer, status int, code, words string) error {
	if a.status != status {
		return fmt.Errorf("HTTP %d, want %d (%.300s)", a.status, status, a.body)
	}
	var out refusalBody
	if err := a.decode(&out); err != nil {
		return err
	}
	if out.Error != code || !strings.Contains(out.Message, words) {
		return fmt.Errorf("refused with %q %q, want %q and words %q", out.Error, out.Message, code, words)
	}
	return nil
}

func (w *world) refusal(ctx context.Context, short, query, device string, status int, code, words string) error {
	u, ok := w.users[short]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", short)
	}
	a, err := w.fetch(ctx, u.token, query, device)
	if err != nil {
		return err
	}
	return checkRefusal(a, status, code, words)
}

func (w *world) unknownTokenRefused(ctx context.Context, status int, code, words string) error {
	a, err := w.fetch(ctx, "nobody-"+randomHex(12), "", "")
	if err != nil {
		return err
	}
	return checkRefusal(a, status, code, words)
}
