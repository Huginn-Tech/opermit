package web

import (
	"encoding/xml"
	"html/template"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// wellFormed fails when the markup of a chart does not close what it opens.
func wellFormed(t *testing.T, markup template.HTML) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader("<x>" + strings.ReplaceAll(string(markup), " data-tips", ` data-tips=""`) + "</x>"))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("%v in %s", err, markup)
		}
	}
}

func TestArcs(t *testing.T) {
	const around, gap = 314.0, 2.5
	for _, counts := range [][]int{{240, 107, 30}, {5}, {1, 0, 0}, {100_000, 1, 1, 1}, {1, 1, 1}} {
		sum, live := 0.0, 0
		for i, length := range arcs(counts, around, gap) {
			if (length > 0) != (counts[i] > 0) || length > 0 && length < 2 {
				t.Errorf("%v: arc %d is %v", counts, i, length)
			}
			sum += length
			if length > 0 {
				live++
			}
		}
		if live > 1 {
			sum += gap * float64(live)
		}
		if math.Abs(sum-around) > 1e-9 {
			t.Errorf("%v: %v of %v", counts, sum, around)
		}
	}
	for _, length := range arcs([]int{0, 0}, around, gap) {
		if length != 0 {
			t.Error("an arc for nothing")
		}
	}
}

func TestShares(t *testing.T) {
	for want, counts := range map[string][]int{
		"63.7% 28.4% 8.0%":  {240, 107, 30},
		"33.3% 33.3% 33.3%": {1, 1, 1},
		"100.0%":            {7},
		"– –":               {0, 0},
	} {
		if got := strings.Join(shares(counts), " "); got != want {
			t.Errorf("%v: %s, want %s", counts, got, want)
		}
	}
}

func TestGasScale(t *testing.T) {
	s := newGasScale(0, 5494, 5_872_280)
	if s.at(bundle.MaxValidationGas) != "100" || !slices.Equal(s.ticks(), []int64{10_000, 100_000, 1_000_000}) {
		t.Errorf("scale %v, ticks %v", s, s.ticks())
	}
	if wide := newGasScale(900, 2*bundle.MaxValidationGas); wide.low != 2 || wide.high != 8 || wide.ticks()[0] != 1000 || !strings.Contains(string(wide.Head()), ">100M</text>") {
		t.Errorf("wide scale %v, ticks %v", wide, wide.ticks())
	}
	if lane := string(s.Lane(0, 0, 0)); strings.Contains(lane, "circle") || strings.Contains(lane, "NaN") {
		t.Errorf("not measured: %s", lane)
	}
	if lane := string(s.Lane(7000, 7000, 7000)); strings.Contains(lane, "range") {
		t.Errorf("one value has no range: %s", lane)
	}
	if head := string(s.Head()); !strings.Contains(head, `<text class="shared" x="`+s.at(sharedLimit)+`%" y="12" data-tip="ERC-7562`) || !strings.Contains(head, endpointTip+`">`+gasName(bundle.MaxValidationGas)+"</text>") {
		t.Errorf("no limit in %s", head)
	}
	for v, want := range map[int64]string{900: "900", 500_000: "500k", 12_000_000: "12M", 12_500_000: "12.5M", 1e9: "1B"} {
		if got := gasName(v); got != want {
			t.Errorf("%d: got %s, want %s", v, got, want)
		}
	}
	if !strings.Contains(string(validationKey), "Opermit limit</a> "+gasName(bundle.MaxValidationGas)) {
		t.Errorf("no limit in %s", validationKey)
	}
	wellFormed(t, s.Head()+s.Lane(5494, 27_548, 44_676)+validationKey)
}

func TestBarAndDial(t *testing.T) {
	if drawBar(0, 10, "") != "" || drawBar(5, 0, "") != "" {
		t.Error("a bar for nothing")
	}
	if got := string(drawBar(20, 10, "v2")); !strings.Contains(got, `width="100%"`) {
		t.Errorf("over the top: %s", got)
	}
	for _, d := range []template.HTML{drawDial(1, 0, ""), drawDial(1, 100, "v1")} {
		if strings.Contains(string(d), "circle") {
			t.Errorf("no share to show: %s", d)
		}
	}
	wellFormed(t, drawBar(1, 3, "v2")+drawDial(5, 3, "red"))
}

func someOps(n int, at time.Time) []activityOp {
	out := make([]activityOp, n)
	for i := range out {
		out[i] = activityOp{Time: at, Gas: 50_000, Outcome: aa.Success, Link: "/tx/0x/0"}
	}
	return out
}

func TestActivitySlots(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 20, 0, 0, time.UTC)
	marks := []activityOp{
		{Link: "failed", Time: now.Add(-time.Minute), Gas: 2_000_000, Outcome: aa.Failed},
		{Link: "cheap", Time: now.Add(-time.Hour), Gas: 1000, Outcome: aa.Success},
		{Link: "dear", Time: now.Add(-2 * time.Hour), Gas: 2_000_000, Outcome: aa.Success},
		{Link: "unknown", Time: now, Outcome: aa.Success},
		{Link: "yesterday", Time: time.Date(2026, 2, 28, 23, 59, 59, 0, time.UTC), Outcome: aa.Reverted},
		{Link: "old", Time: now.AddDate(0, 0, -30), Outcome: aa.Success},
	}
	slots := activity{Now: now, Days: 2, Marks: marks}.slots()
	if len(slots) != 2 || slots[0].Reverted != 1 || slots[1].Ops != 4 || slots[1].Failed != 1 {
		t.Fatalf("slots %+v", slots)
	}
	var order []string
	for _, m := range slots[1].marks {
		order = append(order, m.Link)
	}
	if got := strings.Join(order, " "); got != "dear cheap unknown failed" {
		t.Errorf("order %s", got)
	}
}

func TestFlow(t *testing.T) {
	now := time.Date(2026, 12, 26, 6, 13, 0, 0, time.UTC)
	hour := func(back, ops, pq, failed, reverted int, recent bool) store.Hour {
		at := now.Truncate(time.Hour).Add(-time.Duration(back) * time.Hour)
		return store.Hour{Outcomes: store.Outcomes{Time: at, Ops: ops, Failed: failed, Reverted: reverted}, PostQuantum: pq, Recent: recent}
	}
	hours := []store.Hour{hour(13*24, 9, 9, 0, 0, false), hour(8*24, 80, 51, 1, 20, false), hour(24, 2, 2, 0, 0, false), hour(24, 1, 1, 0, 0, true), hour(0, 5, 4, 0, 1, true)}
	for days, wants := range map[int][]string{
		14: {
			`href="/operations?day=2026-12-18"`, `class="lead"`, ">13 Dec<", `>20<span class="brief"> Dec</span>`, ">Today<", "26 Dec, 6h 13m of 24h, UTC",
			"18 Dec\n80 operations\n51 post-quantum, 8 ECDSA\n1 failed, 20 reverted\"", "25 Dec\n3 operations\n3 post-quantum\"",
			// 67, 8 and 22 of 97 operations in all, 7, 0 and 1 of 8 in the last seven days
			`Post-quantum</span><b class="long">67</b><b class="brief">7</b>`, `<b class="long">8</b><b class="brief">0</b>`, `<b class="long">22</b><b class="brief">1</b>`,
		},
		0: {">26 Dec<", ">06:00<", "26 Dec, 06:00 to 07:00 UTC\n5 operations\n4 post-quantum\n1 reverted\"", "25 Dec, 06:13 to 07:00 UTC\n1 operation\n", `<b class="long">5</b>`},
	} {
		c := drawFlow(hours, now, days)
		wellFormed(t, c.HTML)
		wellFormed(t, c.Key)
		for _, want := range wants {
			if !strings.Contains(string(c.HTML+c.Key), want) {
				t.Errorf("%d days: no %q in %s%s", days, want, c.Key, c.HTML)
			}
		}
		if other := drawFlow(append(hours, store.Hour{Outcomes: store.Outcomes{Time: now, Ops: 1}, Unnamed: true, Recent: true}), now, days); strings.Contains(string(other.HTML+other.Key), "ECDSA") {
			t.Errorf("an unknown signature is named ECDSA: %s", other.Key)
		}
		if empty := string(drawFlow(nil, now, days).HTML); strings.Contains(empty, "NaN") || strings.Contains(empty, "<svg") {
			t.Errorf("empty: %s", empty)
		}
	}
}

// The parts of a column fill it, and each that has an operation is seen.
func TestStacked(t *testing.T) {
	for _, c := range []struct {
		pq, ec, bad, most int
		want              string
	}{
		{8, 8, 1, 289, "10: bad 2, ec 4, pq 3"},
		{51, 8, 21, 289, "46: bad 12, ec 4, pq 28"},
		{0, 0, 3, 3, "166: bad 166"},
		{1, 0, 0, 289, "2: pq 2"},
		{100_000, 1, 1, 100_002, "166: bad 2, ec 1, pq 161"},
		{0, 5, 1, 289, "3: bad 1, ec 2"},
	} {
		svg := stacked(store.Hour{Outcomes: store.Outcomes{Ops: c.pq + c.ec + c.bad, Failed: c.bad}, PostQuantum: c.pq}, c.most, "")
		got := regexp.MustCompile(`^<svg height="(\d+)">`).FindStringSubmatch(svg)[1] + ":"
		for i, r := range regexp.MustCompile(`class="(\w+)" y="\d+" width="100%" height="(\d+)"`).FindAllStringSubmatch(svg, -1) {
			if i > 0 {
				got += ","
			}
			got += " " + r[1] + " " + r[2]
		}
		if got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestActivityMark(t *testing.T) {
	o := store.Op{Hash: "0xbc6f00000000d7fa", TxHash: "0x90e0", Index: 1, Outcome: aa.Reverted, SignatureBytes: 2508, ValidationGas: 131323}
	o.Time = time.Date(2026, 12, 10, 16, 36, 25, 0, time.UTC)
	if m := activityMark(o); m.Tip != "bc6fd7fa 16:36:25 2508 131323 Bundle reverted" || m.Link != "/tx/0x90e0/1" {
		t.Errorf("%+v", m)
	}
}

func TestActivityDraw(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 41, 0, 0, time.UTC)
	home := activity{Now: now, Days: 14, Width: 768, Height: 198, List: "/operations?day="}

	home.Marks = someOps(80, now)
	home.Marks[0].Tip = `<script>"`
	c := home.Draw()
	wellFormed(t, c.HTML)
	svg := string(c.HTML)
	if c.Many || strings.Count(svg, "tabindex") != 80 || strings.Contains(svg, "<script") {
		t.Errorf("80 operations: %v", c.Note)
	}
	if !strings.Contains(svg, "/operations?day=2026-12-22") || !strings.Contains(svg, "19h 41m of 24h, UTC") {
		t.Error("today has no link or no hour")
	}

	for _, want := range []string{">9<small> Dec</small>", ">Today<", "80 operations in 14 days"} {
		if !strings.Contains(svg, want) {
			t.Errorf("no %s in %s", want, svg)
		}
	}

	home.Marks = someOps(400, now)
	if c = home.Draw(); !c.Many || strings.Contains(string(c.HTML), "tabindex") {
		t.Error("400 operations on one day do not fit as dots")
	}

	home.Marks = someOps(maxDots+1, now)
	home.Counts = []store.Outcomes{{Time: now, Ops: 100_000, Failed: 20, Reverted: 1}}
	c = home.Draw()
	wellFormed(t, c.HTML)
	if svg = string(c.HTML); !c.Many || !strings.Contains(svg, ">100k<") && !strings.Contains(svg, ">100,000<") || len(svg) > 5000 {
		t.Errorf("100,000 operations: %d bytes, %s", len(svg), svg)
	}

	c = activity{Now: now, Days: 14, Width: 354, Height: 140}.Draw()
	wellFormed(t, c.HTML)
	if strings.Contains(string(c.HTML), "NaN") || !strings.Contains(string(c.HTML), "0 operations in") {
		t.Errorf("empty: %s", c.HTML)
	}
}

func TestRing(t *testing.T) {
	got := drawRing(112, 12, "operations", []ringPart{{"Account", 240, "s1", "/operations?payer=account"}, {`<b>`, 107, "s2", ""}, {"Not charged", 30, "hol", ""}, {"Unknown", 0, "unk", ""}})
	wellFormed(t, got)
	if s := string(got); !strings.Contains(s, ">377<") || strings.Contains(s, "<b>\n") || strings.Count(s, "<circle") != 4 || strings.Contains(s, "role=") {
		t.Errorf("ring %s", s)
	}
	wellFormed(t, drawRing(112, 12, "operations", nil))
}
