package web

import (
	"cmp"
	"fmt"
	"html/template"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The charts are SVG written here, so a page shows them before any script
// runs. Positions across are percentages and everything else is in pixels: a
// chart fills its place at every width, its dots stay round and its lines
// thin. A size that comes from a number is an attribute, never a style. Texts
// and links from the caller are escaped here.

var escaped = template.HTMLEscapeString

// px writes a coordinate or a percentage with two decimals at most.
func px(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// told is a tooltip that a screen reader gets as well.
func told(text string) string {
	text = escaped(text)
	return ` data-tip="` + text + `" aria-label="` + strings.ReplaceAll(text, "\n", ", ") + `"`
}

// gasTone is the color class of an amount of validation gas, v0 when it was
// not measured.
func gasTone(gas int64) string {
	switch {
	case gas <= 0:
		return "v0"
	case gas < 100_000:
		return "v1"
	case gas < 1_000_000:
		return "v2"
	}
	return "v3"
}

// drawBar is a value as a part of top. The class sets its color.
func drawBar(value, top int64, class string) template.HTML {
	if value <= 0 || top <= 0 {
		return ""
	}
	width := min(100, max(0.4, float64(value)/float64(top)*100))
	return template.HTML(fmt.Sprintf(`<svg class="bar %s" width="%s%%" aria-hidden="true"></svg>`, escaped(class), px(width)))
}

// drawDial is a small ring that shows how much of a limit was used. Under 2 % it
// would show nothing, so only its place is kept.
func drawDial(used, limit int64, class string) template.HTML {
	const radius, around = 7, 2 * math.Pi * 7
	var share float64
	if limit > 0 {
		share = min(1, float64(used)/float64(limit))
	}
	if share < 0.02 {
		return `<svg class="dial" width="18" height="18" aria-hidden="true"></svg>`
	}
	return template.HTML(fmt.Sprintf(`<svg class="dial %s" width="18" height="18" aria-hidden="true"><circle cx="9" cy="9" r="%d"/>`+
		`<circle class="used" cx="9" cy="9" r="%[2]d" transform="rotate(-90 9 9)" stroke-dasharray="%s 99"/></svg>`,
		escaped(class), radius, px(share*around)))
}

// ringPart is one part of a ring. Its class is s1, s2, hol for an outline or unk
// for a quiet gray.
type ringPart struct {
	Name        string
	N           int
	Class, Link string
}

// drawRing draws the parts of a total as arcs, with a legend beside them.
func drawRing(size, width int, label string, parts []ringPart) template.HTML {
	counts, names := make([]int, len(parts)), make([]string, len(parts))
	total := 0
	for i, p := range parts {
		counts[i], names[i] = p.N, p.Name+" "+num(p.N)
		total += p.N
	}
	const gap = 2.5
	middle, radius := float64(size)/2, float64(size-width)/2
	lengths, percent := arcs(counts, 2*math.Pi*radius, gap), shares(counts)

	var b strings.Builder
	fmt.Fprintf(&b, `<div class="ring"><svg width="%d" height="%[1]d" role="img" aria-label="%s" data-tips><g aria-hidden="true" transform="rotate(-90 %s %[3]s)">`,
		size, escaped(strings.Join(names, ", ")), px(middle))
	circle := func(class string, width, length, at float64, tip string) {
		fmt.Fprintf(&b, `<circle class="%s" cx="%s" cy="%[2]s" r="%s" stroke-width="%s" stroke-dasharray="%s 9999" stroke-dashoffset="%s"%s/>`,
			escaped(class), px(middle), px(radius), px(width), px(length), px(-at), tip)
	}
	if total == 0 {
		circle("unk", float64(width), 9999, 0, "")
	}
	at := 0.0
	for i, p := range parts {
		if p.N == 0 {
			continue
		}
		open, end := fmt.Sprintf(`<g class="k%d">`, i), "</g>"
		if p.Link != "" {
			open, end = fmt.Sprintf(`<a class="k%d" href="%s" tabindex="-1">`, i, escaped(p.Link)), "</a>"
		}
		b.WriteString(open)
		tip := fmt.Sprintf("%s\n%s of %s, %s", p.Name, num(p.N), num(total), percent[i])
		circle(p.Class, float64(width), lengths[i], at, ` data-tip="`+escaped(tip)+`"`)
		if p.Class == "hol" { // the outline is what the ground leaves of the arc
			circle("hole", float64(width)-2.6, max(0, lengths[i]-2.6), at+1.3, "")
		}
		b.WriteString(end)
		at += lengths[i] + gap
	}
	fmt.Fprintf(&b, `</g><text x="50%%" y="%s" class="total">%s</text><text x="50%%" y="%s">%s</text></svg><ul>`,
		px(middle+3), num(total), px(middle+20), escaped(label))
	for i, p := range parts {
		name := "<span>" + escaped(p.Name) + "</span>"
		if p.Link != "" {
			name = `<a href="` + escaped(p.Link) + `">` + name + "</a>"
		}
		fmt.Fprintf(&b, `<li class="k%d"><i class="%s"></i>%s<b>%s</b><em>%s</em></li>`, i, escaped(p.Class), name, num(p.N), percent[i])
	}
	b.WriteString("</ul></div>")
	return template.HTML(b.String())
}

// arcs divides the way around a ring among the counts, with a gap after each
// of several arcs. An arc is 2 px at least; the longest one gives the
// difference.
func arcs(counts []int, around, gap float64) []float64 {
	total, live, longest := 0, 0, 0
	for i, n := range counts {
		total += n
		if n > 0 {
			live++
		}
		if n > counts[longest] {
			longest = i
		}
	}
	if live == 1 {
		gap = 0
	}
	out := make([]float64, len(counts))
	rest := around
	for i, n := range counts {
		if n > 0 {
			out[i] = max(2, float64(n)/float64(total)*around-gap)
			rest -= out[i] + gap
		}
	}
	if live > 0 {
		out[longest] += rest
	}
	return out
}

// shares are the percentages of counts in their sum.
func shares(counts []int) []string {
	total := 0
	for _, n := range counts {
		total += n
	}
	out := make([]string, len(counts))
	for i, n := range counts {
		out[i] = pct(float64(n), float64(total))
	}
	return out
}

// drawColumns is a row of small columns, one per day, today last. top is the
// value with the full height.
func drawColumns(values []float64, tips []string, top float64, label string) template.HTML {
	const height = 21
	var b strings.Builder
	for i, v := range values {
		size := `class="none"`
		if v > 0 && top > 0 {
			size = `height="` + px(min(height, max(2, math.Round(v/top*height)))) + `"`
		}
		fmt.Fprintf(&b, `<svg %s data-tip="%s"></svg>`, size, escaped(tips[i]))
	}
	return template.HTML(`<span class="cols" role="img" data-tips aria-label="` + escaped(label) + `">` + b.String() + "</span>")
}

// slotOf is the number of the day or hour that holds t, counted from first.
func slotOf(t, first time.Time, step time.Duration) int {
	return int(math.Floor(float64(t.Sub(first)) / float64(step)))
}

// gasScale is a logarithmic scale for validation gas.
type gasScale struct{ low, high float64 } // powers of ten

// sharedLimit is MAX_VERIFICATION_GAS of ERC-7562: in the mempool that bundlers
// share, the verificationGasLimit of an operation has to be below it.
const (
	sharedLimit = 500_000
	sharedTip   = "ERC-7562, shared mempool\nverificationGasLimit below 500,000"
)

// endpointTip says what bundle.MaxValidationGas is of.
var endpointTip = "Opermit's bundler\n" + validationLimit

// newGasScale reaches from 4,000 gas to what the public endpoint accepts, and
// further when a value needs it.
func newGasScale(values ...int64) gasScale {
	s := gasScale{math.Log10(4000), math.Log10(bundle.MaxValidationGas)}
	for _, v := range values {
		if v > 0 {
			p := math.Log10(float64(v))
			if p < s.low {
				s.low = math.Floor(p)
			}
			if p > s.high {
				s.high = math.Ceil(p)
			}
		}
	}
	return s
}

// at is the place of a value in percent of the width.
func (s gasScale) at(gas int64) string {
	return px((math.Log10(float64(gas)) - s.low) / (s.high - s.low) * 100)
}

// ticks are the powers of ten inside the scale, but none so close to the limit of
// the endpoint that their names would touch.
func (s gasScale) ticks() []int64 {
	var out []int64
	for p := math.Floor(s.low) + 1; p <= s.high; p++ {
		if math.Abs(p-math.Log10(bundle.MaxValidationGas)) > 0.2 {
			out = append(out, int64(math.Round(math.Pow(10, p))))
		}
	}
	return out
}

// gasName is a round amount of gas in few letters.
func gasName(v int64) string {
	switch {
	case v >= 1e9:
		return px(float64(v)/1e9) + "B"
	case v >= 1e6:
		return px(float64(v)/1e6) + "M"
	case v >= 1e3:
		return px(float64(v)/1e3) + "k"
	}
	return num(v)
}

// Head names the lines of the scale, for the head of the column.
func (s gasScale) Head() template.HTML {
	var b strings.Builder
	b.WriteString(`<div class="scale"><svg class="lane head">`)
	for _, v := range s.ticks() {
		fmt.Fprintf(&b, `<text x="%s%%" y="12">%s</text>`, s.at(v), gasName(v))
	}
	fmt.Fprintf(&b, `<text class="shared" x="%s%%" y="12" data-tip="%s">%s</text>`, s.at(sharedLimit), sharedTip, gasName(sharedLimit))
	fmt.Fprintf(&b, `<text x="%s%%" y="12" data-tip="%s">%s</text></svg></div>`, s.at(bundle.MaxValidationGas), endpointTip, gasName(bundle.MaxValidationGas))
	return template.HTML(b.String())
}

// Lane is one row on the scale: a thin line through all of it, a thicker one
// from the lowest to the highest value and a dot at the median. Without a
// measurement there are only the lines of the scale.
func (s gasScale) Lane(low, median, high int64) template.HTML {
	var b strings.Builder
	says := "Not measured"
	if median > 0 {
		says = num(median) + " validation gas"
		if low > 0 && low < high {
			says = fmt.Sprintf("Median %s\n%s to %s", num(median), num(low), num(high))
		}
	}
	fmt.Fprintf(&b, `<svg class="lane %s" role="img" data-tips aria-label="%s">`, gasTone(median), strings.ReplaceAll(says, "\n", ", "))
	for _, v := range s.ticks() {
		fmt.Fprintf(&b, `<rect class="tick" x="%s%%" y="-1" width="1" height="100%%"/>`, s.at(v))
	}
	for _, v := range []int64{sharedLimit, bundle.MaxValidationGas} {
		fmt.Fprintf(&b, `<rect class="tick limit" x="%s%%" y="-1" width="1" height="100%%"/>`, s.at(v))
	}
	if median > 0 {
		b.WriteString(`<line class="lead" x2="100%" y1="50%" y2="50%"/>`)
		if low > 0 && low < high {
			fmt.Fprintf(&b, `<line class="range" x1="%s%%" x2="%s%%" y1="50%%" y2="50%%"/>`, s.at(low), s.at(high))
		}
		fmt.Fprintf(&b, `<circle cx="%s%%" cy="50%%" r="5" data-tip="%s"/>`, s.at(median), says)
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

// drawFlow is the operations of the last days, or of the last 24 hours when days
// is 0: one column each, post-quantum at the bottom and failures on top. The key
// counts what is shown, on a phone the last seven days.
func drawFlow(hours []store.Hour, now time.Time, days int) activityChart {
	n, step, by, few := days, 24*time.Hour, "day", 7
	if days == 0 {
		n, step, by, few = 25, time.Hour, "hour", 25 // 24 hours reach into 25 of them
	}
	first := now.UTC().Truncate(step).Add(-step * time.Duration(n-1))
	slots, most := make([]store.Hour, n), 4
	rest, restTip := "ECDSA", "an ECDSA"
	for _, h := range hours {
		if i := slotOf(h.Time, first, step); i >= 0 && i < n && (days > 0 || h.Recent) {
			slots[i].Add(h)
			most = max(most, slots[i].Ops)
			if h.Unnamed {
				rest, restTip = "Other", "another"
			}
		}
	}

	class, hatch := "flow by-"+by, `<rect width="100%" height="100%" fill="url(#hatch-`+by+`)"/>`
	if most > 9 {
		class += " tens"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="%s" role="group" aria-label="Operations by %s">`, class, by)
	for i, s := range slots {
		at, last := first.Add(step*time.Duration(i)), i == n-1
		name, date := day(at), at.Format("15:04")
		switch {
		case days == 0:
			from := at
			if i == 0 { // of the hour that began 24 hours ago, only what is inside them counts
				from = now.UTC().Add(-24 * time.Hour)
			}
			name += from.Format(", 15:04 to ") + at.Add(step).Format("15:04 UTC")
			if at.Hour() == 0 {
				date = day(at)
			} else if at.Hour()%3 != 0 {
				date = ""
			}
		case last:
			gone := now.Sub(at)
			name += fmt.Sprintf(", %dh %02dm of 24h, UTC", int(gone.Hours()), int(gone.Minutes())%60)
			date = "Today"
		case i == 0 || at.Day() == 1:
			date = day(at)
		default:
			date = strconv.Itoa(at.Day())
			if i == n-few { // the first one there
				date += `<span class="brief">` + at.Format(" Jan") + "</span>"
			}
		}
		b.WriteString(`<div class="slot">`)
		date = `<span class="d" aria-hidden="true">` + date + "</span>"
		if s.Ops == 0 {
			b.WriteString(date + "</div>")
			continue
		}
		open, end := `<span role="img" tabindex="0"`, "</span>"
		if days > 0 {
			open, end = `<a href="/operations?day=`+at.Format("2006-01-02")+`"`, "</a>"
		}
		if s.Ops == most || last && days > 0 {
			open += ` class="lead"`
		}
		b.WriteString(open + " data-tips" + told(name+"\n"+plural(s.Ops, "operation")+split("post-quantum", s.PostQuantum, strings.Replace(rest, "Other", "other", 1), s.Rest())+split("failed", s.Failed, "reverted", s.Reverted)) +
			"><b>" + layout{short: days == 0}.write(s.Ops) + "</b>" + stacked(s, most, hatch) + date + end + "</div>")
	}
	b.WriteString("</div>")

	var all, late store.Hour
	for i, s := range slots {
		all.Add(s)
		if i >= n-few {
			late.Add(s)
		}
	}
	key := `<ul class="key">`
	for _, k := range []struct {
		mark, name, tip string
		all, late       int
	}{
		{`<i class="sq pq"></i>`, "Post-quantum", "Successful, with an " + aa.MLDSA44 + ", " + aa.LMS + ", " + aa.WOTS + " or " + aa.SPHINCS + " signature", all.PostQuantum, late.PostQuantum},
		{`<i class="sq ec"></i>`, rest, "Successful, with " + restTip + " signature", all.Rest(), late.Rest()},
		// the pattern is here because one inside a hidden column does not draw
		{`<svg class="sq"><pattern id="hatch-` + by + `" width="4" height="4" patternUnits="userSpaceOnUse" patternTransform="rotate(45)"><rect class="cut" width="1.5" height="4"/></pattern><rect class="bad" width="100%" height="100%"/>` + hatch + "</svg>", "Failed or reverted", "With any signature", all.Bad(), late.Bad()},
	} {
		key += "<li>" + k.mark + `<span data-tip="` + k.tip + `">` + k.name + `</span><b class="long">` + num(k.all) + `</b><b class="brief">` + num(k.late) + "</b></li>"
	}
	return activityChart{Note: "Operations by " + by + ", UTC", Tip: "An operation sent in two bundles counts twice", HTML: template.HTML(b.String()), Key: template.HTML(key + "</ul>")}
}

// split is a line of a tooltip with the parts that are not 0.
func split(one string, n int, other string, m int) string {
	switch {
	case n > 0 && m > 0:
		return "\n" + num(n) + " " + one + ", " + num(m) + " " + other
	case n > 0:
		return "\n" + num(n) + " " + one
	case m > 0:
		return "\n" + num(m) + " " + other
	}
	return ""
}

// stacked is one column in whole pixels, as high as its part of most. In one of
// 8 px or more failures get at least 2, so that a single one is seen. From 6 px
// on they are hatched: red and green can look the same.
func stacked(s store.Hour, most int, hatch string) string {
	const top = 166
	part := func(n, of, height int) int { return int(math.Round(float64(n) / float64(of) * float64(height))) }
	height := max(2, part(s.Ops, most, top))
	bad, gap, seam, good := 0, 0, 0, s.Ops-s.Bad()
	switch {
	case good == 0:
		bad = height
	case s.Bad() > 0 && height >= 8:
		bad, gap = min(height-2, max(2, part(s.Bad(), most, top))), 1
	case s.Bad() > 0:
		bad = min(height-1, max(1, part(s.Bad(), most, top)))
	}
	rest := height - bad - gap
	if height >= 24 && s.PostQuantum > 0 && s.Rest() > 0 {
		seam = 1
	}
	ec := 0
	if s.Rest() > 0 {
		if ec = rest; s.PostQuantum > 0 {
			ec = min(rest-seam-1, max(1, part(s.Rest(), good, rest-seam)))
		}
	}
	out, y := fmt.Sprintf(`<svg height="%d">`, height), 0
	for _, r := range []struct {
		class       string
		height, gap int
	}{{"bad", bad, gap}, {"ec", ec, seam}, {"pq", rest - ec - seam, 0}} {
		if r.height > 0 {
			out += fmt.Sprintf(`<rect class="%s" y="%d" width="100%%" height="%d"/>`, r.class, y, r.height)
		}
		y += r.height + r.gap
	}
	if bad >= 6 {
		out += fmt.Sprintf(`<svg height="%d">%s</svg>`, bad, hatch)
	}
	return out + "</svg>"
}

// maxDots is the most operations the chart of an address shows one by one.
const maxDots = 1000

// activityOp is one operation in the activity chart.
type activityOp struct {
	Time    time.Time
	Gas     int64 // validation gas, 0 when not measured
	Outcome string
	Link    string
	Tip     string // short: site.js writes it out, see said there
}

func activityMark(o store.Op) activityOp {
	hash := cmp.Or(o.Hash, o.TxHash)
	tip := fmt.Sprintf("%s%s %s %d %d", hash[2:6], hash[len(hash)-4:], o.Time.UTC().Format("15:04:05"), o.SignatureBytes, o.ValidationGas)
	if o.Outcome != aa.Success {
		tip += " " + word(o.Outcome)
	}
	if why := o.Why(); why != nil && why.Raw != "" {
		tip += ", " + why.Label
	}
	return activityOp{o.Time, o.ValidationGas, o.Outcome, path(o), tip}
}

func (m activityOp) failed() bool { return m.Outcome == aa.Failed || m.Outcome == aa.Reverted }

// level puts the operations of a day in order: the most gas at the bottom,
// failures on top.
func (m activityOp) level() int {
	level := int('3' - gasTone(m.Gas)[1])
	if m.failed() {
		level += 4
	}
	return level
}

// activity is the operations of an address in some days. Marks has all of them.
// When these are more than maxDots, Counts is read in their place.
type activity struct {
	Now           time.Time
	Days          int
	Width, Height int // the least width the chart is laid out for
	Marks         []activityOp
	Counts        []store.Outcomes
	List          string // the list of a day: the date is put behind it
}

// activityChart is the drawing and the words around it.
type activityChart struct {
	Many      bool // columns, not dots
	Note, Tip string
	Key, HTML template.HTML
}

// slot is one day of the chart.
type slot struct {
	store.Outcomes
	marks []activityOp
}

// slots sorts the operations into the days of the chart, the oldest first.
func (a activity) slots() []slot {
	const step = 24 * time.Hour
	n := a.Days
	first := a.Now.UTC().Truncate(step).Add(-step * time.Duration(n-1))
	out := make([]slot, n)
	for i := range out {
		out[i].Time = first.Add(step * time.Duration(i))
	}
	if len(a.Marks) > maxDots {
		for _, c := range a.Counts {
			if i := slotOf(c.Time, first, step); i >= 0 && i < n {
				out[i].Ops += c.Ops
				out[i].Failed += c.Failed
				out[i].Reverted += c.Reverted
			}
		}
		return out
	}
	for _, m := range a.Marks {
		i := slotOf(m.Time, first, step)
		if i < 0 || i >= n {
			continue
		}
		s := &out[i]
		s.Ops++
		switch m.Outcome {
		case aa.Failed:
			s.Failed++
		case aa.Reverted:
			s.Reverted++
		}
		s.marks = append(s.marks, m)
	}
	for _, s := range out {
		slices.SortStableFunc(s.marks, func(x, y activityOp) int {
			if d := x.level() - y.level(); d != 0 {
				return d
			}
			return x.Time.Compare(y.Time)
		})
	}
	return out
}

// layout is the measures that all days of a chart share, in pixels.
type layout struct {
	column float64 // width of a day when the chart is at its narrowest
	pitch  int     // from dot to dot, 0 when the days are columns
	across int     // dots side by side
	top    float64 // kept free for the numbers
	above  bool    // the failures stand above the total, not beside it
	short  bool    // 1.2k in place of 1,234
}

func (l layout) tight() bool { return l.column < 44 }

// write is a number over a day.
func (l layout) write(n int) string {
	switch {
	case !l.short || n < 1000:
		return num(n)
	case n < 9950:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
	}
	return num((n+500)/1000) + "k"
}

// textWidth of a number in the 12 px type of the chart, whose digits are
// equally wide.
func textWidth(s string) float64 {
	const digit = 7.3
	w := 0.0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			w += digit
		} else {
			w += digit / 2
		}
	}
	return w
}

// layout finds the largest dots with which the busiest day fits, in the
// narrowest stack that does.
func (a activity) layout(slots []slot, width int) layout {
	l := layout{column: float64(width) / float64(len(slots)), top: 16}
	most, total, dots := 0, 0, 0
	for _, s := range slots {
		most, total, dots = max(most, s.Ops), total+s.Ops, dots+len(s.marks)
		l.short = l.short || textWidth(num(s.Ops)) >= l.column-3
	}
	for _, s := range slots {
		if s.Bad() > 0 && textWidth(l.write(s.Ops))+textWidth(l.write(s.Bad()))+19 > l.column {
			l.above, l.top = true, 30
		}
	}
	if dots < total {
		return l
	}
	pitches, margin := []int{10, 9, 8, 7, 6}, 10.0
	if l.column < 50 {
		pitches = append(pitches, 5)
	}
	if l.tight() {
		margin = 4
	}
	for _, pitch := range pitches {
		widest := max(1, int(l.column-margin)/pitch)
		for n := min(2, widest); n <= widest; n++ {
			if (most+n-1)/n*pitch <= a.Height-int(l.top) {
				l.pitch, l.across = pitch, n
				return l
			}
		}
	}
	return l
}

// Draw is one dot per operation, stacked by day, or one column per day when
// there are too many for that. No dot ever stands for several operations.
func (a activity) Draw() activityChart {
	slots := a.slots()
	l := a.layout(slots, a.Width)
	many, class := l.pitch == 0, fmt.Sprintf("dots p%d x%d", l.pitch, l.across)
	if l.above {
		class += " up"
	}
	if many {
		class += " many"
	}
	most := 1
	for _, s := range slots {
		most = max(most, s.Ops)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="%s" data-tips role="group" aria-label="Operations by day"><p class="vh">%s</p><div class="plot">`, class, inAll(slots, a.Days))
	for i, s := range slots {
		fmt.Fprintf(&b, `<div class="day" data-day="%s">`, s.Time.Format("2 Jan 2006"))
		if last := i == len(slots)-1; s.Ops > 0 || last {
			a.numbers(&b, l, s, last)
		}
		switch {
		case s.Ops == 0:
		case many:
			drawColumn(&b, s.Outcomes, max(2, float64(s.Ops)/float64(most)*(float64(a.Height)-l.top-2)))
		default:
			drawDots(&b, s.marks)
		}
		b.WriteString(dateText(l, s.Time, i, len(slots)) + "</div>")
	}
	b.WriteString("</div></div>")

	c := activityChart{Many: many, HTML: template.HTML(b.String()), Key: activityKey(many, slots)}
	if many {
		c.Note = "Operations by day"
	} else {
		c.Note, c.Tip = "By validation gas", "One dot per operation\nThe highest validation gas at the bottom, failures on top\n"
	}
	c.Tip += "An operation sent in two bundles counts twice"
	return c
}

// inAll says what the chart shows together.
func inAll(slots []slot, days int) string {
	total, bad := 0, 0
	for _, s := range slots {
		total, bad = total+s.Ops, bad+s.Bad()
	}
	return fmt.Sprintf("%s in %s, %s failed or reverted", plural(total, "operation"), plural(days, "day"), num(bad))
}

// dayTag is the element with the numbers of a day, whose ground is the whole
// day: a link to its list where there is one. It has a tooltip only where that
// says more than what is seen.
func (a activity) dayTag(l layout, s slot, last bool) (open, end string) {
	name := day(s.Time)
	if last {
		gone := a.Now.Sub(s.Time)
		name += fmt.Sprintf(", %dh %02dm of 24h, UTC", int(gone.Hours()), int(gone.Minutes())%60)
	}
	says := name + "\n" + plural(s.Ops, "operation") + split("failed", s.Failed, "reverted", s.Reverted)
	if a.List == "" || s.Ops == 0 {
		return `<span class="n" role="img" tabindex="0"` + told(says) + ">", "</span>"
	}
	label := told(says)
	if !last && !l.tight() && s.Bad() == 0 {
		label = ` aria-label="` + strings.ReplaceAll(says, "\n", ", ") + `"`
	}
	return `<a class="n" href="` + escaped(a.List+s.Time.Format("2006-01-02")) + `"` + label + ">", "</a>"
}

// dateText names a day under the line.
func dateText(l layout, t time.Time, i, n int) string {
	text, month := strconv.Itoa(t.Day()), t.Format(" Jan")
	switch {
	case l.tight():
	case i == n-1:
		text = "Today"
	case i == 0 || t.Day() == 1:
		text += "<small>" + month + "</small>"
	}
	return `<span class="d" aria-hidden="true">` + text + "</span>"
}

// numbers writes the total over a day and, behind a small red ring, how many
// of them failed or were reverted.
func (a activity) numbers(b *strings.Builder, l layout, s slot, last bool) {
	open, end := a.dayTag(l, s, last)
	b.WriteString(open)
	if s.Ops > 0 {
		b.WriteString("<b>" + l.write(s.Ops) + "</b>")
	}
	if s.Bad() > 0 {
		b.WriteString("<i>" + l.write(s.Bad()) + "</i>")
	}
	b.WriteString(end)
}

// drawColumn is a day without dots. The failed part stands on top at its true
// height, or not at all under 2 px: the number over the column still says it.
func drawColumn(b *strings.Builder, c store.Outcomes, stack float64) {
	bad, rest := stack*float64(c.Bad())/float64(c.Ops), stack
	if bad < 2 {
		bad = 0
	} else {
		rest -= bad + 1.5
	}
	b.WriteString(`<div class="stack">`)
	if bad > 0 {
		b.WriteString(`<svg class="no" height="` + px(bad) + `"></svg>`)
	}
	if rest > 0 && c.Bad() < c.Ops {
		b.WriteString(`<svg height="` + px(rest) + `"></svg>`)
	}
	b.WriteString("</div>")
}

// drawDots writes the operations of a day. They are for the pointer: with the
// keyboard, and for a screen reader, the day opens the list of them. There are
// hundreds, so each has only what the stylesheet and the script cannot know.
func drawDots(b *strings.Builder, marks []activityOp) {
	b.WriteString(`<div class="stack" aria-hidden="true">`)
	for _, m := range marks {
		class := gasTone(m.Gas)
		if m.failed() {
			class += " bad"
		}
		fmt.Fprintf(b, `<a href="%s" class="%s" tabindex="-1" data-tip="%s"></a>`, escaped(m.Link), class, escaped(m.Tip))
	}
	b.WriteString("</div>")
}

// activityKey says what the marks of the activity chart are. It names only the
// tones that occur.
func activityKey(many bool, slots []slot) template.HTML {
	if many {
		return `<ul class="key"><li><i class="sq"></i>Operations</li><li><i class="sq no"></i>Failed or reverted</li></ul>`
	}
	seen := map[string]bool{}
	for _, s := range slots {
		seen["bad"] = seen["bad"] || s.Bad() > 0
		for _, m := range s.marks {
			seen[gasTone(m.Gas)] = true
		}
	}
	out := `<ul class="key">`
	for _, k := range []struct{ tone, item string }{
		{"v1", `<li><i class="od v1"></i><span>Under </span><span>&lt;</span>100k</li>`},
		{"v2", `<li><i class="od v2"></i>100k to 1M</li>`},
		{"v3", `<li><i class="od v3"></i><span>Over </span><span>&gt;</span>1M</li>`},
		{"bad", `<li class="fl"><i class="od bad v1"></i>Failed or reverted</li>`},
	} {
		if seen[k.tone] {
			out += k.item
		}
	}
	return template.HTML(out + "</ul>")
}

// validationKey says what the marks of a lane are.
var validationKey = template.HTML(`<ul class="key"><li><i class="range"></i>Lowest to highest</li><li><i class="median"></i>Median</li><li class="erc"><i class="limit"></i><a class="lk" href="https://eips.ethereum.org/EIPS/eip-7562#limitations" data-tip="` + sharedTip + `">ERC-7562 limit</a> ` + gasName(sharedLimit) + `</li>` +
	`<li class="erc"><i class="limit"></i><a class="lk" href="/developers#limits" data-tip="` + endpointTip + `">Opermit limit</a> ` + gasName(bundle.MaxValidationGas) + `</li></ul>`)
