package metrics

import (
	"context"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"order-sync/internal/domain"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../../" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An alert on a metric that was renamed never fires, and nobody notices.
func TestAlertsUseMetricsThatExist(t *testing.T) {
	stats := func(context.Context) (domain.QueueStats, error) { return domain.QueueStats{}, nil }
	res := httptest.NewRecorder()
	New(stats, []string{"t"}).Handler().ServeHTTP(res, httptest.NewRequest("GET", "/metrics", nil))
	exposed := res.Body.String()

	used := regexp.MustCompile(`\border_sync_[a-z_]+`).FindAllString(read(t, "ops/prometheus/rules.yml"), -1)
	if len(used) == 0 {
		t.Fatal("found no metrics in the rules")
	}
	for _, name := range used {
		if !strings.Contains(exposed, "\n"+name+" ") && !strings.Contains(exposed, "\n"+name+"{") {
			t.Errorf("the rules use %s, which is not exposed", name)
		}
	}
}

// Whoever is paged follows this link first.
func TestAlertsLinkToRunbookSections(t *testing.T) {
	anchors := map[string]bool{}
	for _, heading := range regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllStringSubmatch(read(t, "RUNBOOK.md"), -1) {
		// The way GitHub does it: lower case, no punctuation, dashes for spaces.
		text := regexp.MustCompile(`[^a-z0-9 _-]`).ReplaceAllString(strings.ToLower(heading[1]), "")
		anchors[strings.ReplaceAll(text, " ", "-")] = true
	}
	rules := read(t, "ops/prometheus/rules.yml")
	links := regexp.MustCompile(`runbook_url: \S+/RUNBOOK\.md#(\S+)`).FindAllStringSubmatch(rules, -1)
	// An alias repeats the annotations, and the link in them, of another alert.
	linked := len(links) + strings.Count(rules, "annotations: *")
	if alerts := strings.Count(rules, "- alert:"); linked != alerts || alerts == 0 {
		t.Errorf("%d alerts, %d with a link to the runbook", alerts, linked)
	}
	for _, link := range links {
		if !anchors[link[1]] {
			t.Errorf("RUNBOOK.md has no section #%s", link[1])
		}
	}
}
