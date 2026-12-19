package steps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// formatSteps are the words of the subscription's formats (С1, slice 2).
func (w *world) formatSteps(sc *godog.ScenarioContext) {
	sc.Step(`^подписка "([^"]*)" отдаёт хост "([^"]*)" в форматах:$`, w.hostInFormats)
	sc.Step(`^в заголовке "([^"]*)" подписки "([^"]*)" есть "([^"]*)"$`, w.headerHas)
	sc.Step(`^в заголовке "([^"]*)" подписки "([^"]*)" есть число$`, w.headerIsNumber)
	sc.Step(`^подписка "([^"]*)" браузеру отвечает страницей$`, w.browserGetsPage)
}

// hostInFormats asks the subscription in every format of the table: the answer is
// 200, of the content type the client expects, has the format's mark and, where the
// format names servers, the host's name.
func (w *world) hostInFormats(ctx context.Context, user, host string, table *godog.Table) error {
	u, ok := w.users[user]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", user)
	}
	name := w.name(host)
	var problems []string
	for _, row := range table.Rows[1:] {
		query, contentType, mark := row.Cells[0].Value, row.Cells[1].Value, row.Cells[2].Value
		// xray JSON is one client config: it names no server, the host is in it by
		// its address, so the name is checked only where the format carries one.
		named := len(row.Cells) < 4 || row.Cells[3].Value == "да"
		err := eventually(ctx, 60*time.Second, func() error {
			a, err := w.fetch(ctx, u.token, query, "")
			if err != nil {
				return err
			}
			if a.status != http.StatusOK {
				return fmt.Errorf("%s: HTTP %d (%.200s)", query, a.status, a.body)
			}
			if got := a.header.Get("Content-Type"); !strings.HasPrefix(got, contentType) {
				return fmt.Errorf("%s: Content-Type %q, want %s", query, got, contentType)
			}
			text := subscriptionText(a.body)
			if !strings.Contains(text, mark) {
				return fmt.Errorf("%s: no %q in %.200q", query, mark, text)
			}
			if named && !strings.Contains(text, name) {
				return fmt.Errorf("%s: host %s is not in %.200q", query, host, text)
			}
			return nil
		})
		if err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func (w *world) header(ctx context.Context, user, name string) (string, error) {
	u, ok := w.users[user]
	if !ok {
		return "", fmt.Errorf("no user %q in this scenario", user)
	}
	a, err := w.fetch(ctx, u.token, "?format=plain", "")
	if err != nil {
		return "", err
	}
	if a.status != http.StatusOK {
		return "", fmt.Errorf("HTTP %d (%.200s)", a.status, a.body)
	}
	return a.header.Get(name), nil
}

func (w *world) headerHas(ctx context.Context, name, user, part string) error {
	v, err := w.header(ctx, user, name)
	if err != nil {
		return err
	}
	if !strings.Contains(v, part) {
		return fmt.Errorf("%s: %q, want %q in it", name, v, part)
	}
	return nil
}

var number = regexp.MustCompile(`^\d+$`)

func (w *world) headerIsNumber(ctx context.Context, name, user string) error {
	v, err := w.header(ctx, user, name)
	if err != nil {
		return err
	}
	if !number.MatchString(strings.TrimSpace(v)) {
		return fmt.Errorf("%s: %q is not a number", name, v)
	}
	return nil
}

func (w *world) browserGetsPage(ctx context.Context, user string) error {
	u, ok := w.users[user]
	if !ok {
		return fmt.Errorf("no user %q in this scenario", user)
	}
	a, err := w.p.once(ctx, http.MethodGet, "/sub/"+u.token, nil, map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/130.0",
		"Accept":     "text/html,application/xhtml+xml",
	})
	if err != nil {
		return err
	}
	if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/html") ||
		!strings.Contains(strings.ToLower(string(a.body)), "<html") {
		return fmt.Errorf("HTTP %d, %q, %.120q", a.status, a.header.Get("Content-Type"), a.body)
	}
	return nil
}
