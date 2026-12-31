package app

import (
	"fmt"
	"html/template"
	"strings"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// drawing makes an SVG out of a graph. All names come from programs, so every text is escaped.
type drawing struct {
	b      strings.Builder
	status map[string]string // by place, in the picture of a run
}

const (
	boxH = 46.0
	gapX = 30.0
	gapY = 14.0
	padX = 16.0
	padY = 30.0
)

func esc(s string) string { return template.HTMLEscapeString(s) }

func boxW(p pawl.Part) float64 {
	return min(230, max(96, float64(len([]rune(p.Name)))*7.6+46))
}

func (d *drawing) size(ps []pawl.Part) (w, h float64) {
	h = boxH
	for i, p := range ps {
		pw, ph := d.one(p)
		if i > 0 {
			w += gapX
		}
		w, h = w+pw, max(h, ph)
	}
	return max(w, 40), h
}

func (d *drawing) one(p pawl.Part) (w, h float64) {
	if len(p.Ways) == 0 {
		return boxW(p), boxH
	}
	h = padY + 12
	for i, x := range p.Ways {
		pw, ph := d.size(x.Parts)
		if p.Kind == "branch" {
			pw += float64(len([]rune(short(x.Label, 24))))*6.6 + 14
		}
		w = max(w, pw)
		if i > 0 {
			h += gapY
		}
		h += ph
	}
	return max(w+2*padX+24, boxW(p)+60), h
}

func (d *drawing) line(x1, y1, x2, y2 float64) {
	if y1 == y2 {
		fmt.Fprintf(&d.b, `<path class="w" d="M%.1f %.1fH%.1f"/>`, x1, y1, x2)
		return
	}
	m := (x1 + x2) / 2
	fmt.Fprintf(&d.b, `<path class="w" d="M%.1f %.1fC%.1f %.1f %.1f %.1f %.1f %.1f"/>`, x1, y1, m, y1, m, y2, x2, y2)
}

func (d *drawing) row(ps []pawl.Part, x, y, h float64, at string) (end float64) {
	mid := y + h/2
	if len(ps) == 0 {
		return x
	}
	for i, p := range ps {
		w, ph := d.one(p)
		if i > 0 {
			d.line(x-gapX, mid, x, mid)
		}
		d.part(p, x, mid-ph/2, w, ph, at)
		x += w + gapX
	}
	return x - gapX
}

var signs = map[string]string{
	"step": "", "sleep": "M0-6a6 6 0 1 0 .1 0M0-3v3l2 2", "event": "M-5-1h10M-5-1v5h10v-5M-5-1l5-4 5 4", "ask": "M-2.5-3a2.6 2.6 0 1 1 3.6 2.4C.3-.2 0 .3 0 1.2M0 4v.2",
}

func (d *drawing) part(p pawl.Part, x, y, w, h float64, at string) {
	path, tip := at+p.Name, p.Name
	if p.About != "" {
		tip += ": " + p.About
	}
	cls := "p k-" + p.Kind
	if d.status != nil {
		st := d.status[path]
		if st == "" {
			st = "none"
		}
		cls += " s-" + st
		tip += " (" + strings.TrimSuffix(word(st), "none") + ")"
		if st == "none" {
			tip = strings.TrimSuffix(tip, " ()") + " (not reached)"
		}
	}
	name := short(p.Name, 28)
	if len(p.Ways) == 0 {
		fmt.Fprintf(&d.b, `<g class="%s"><title>%s</title>`, cls, esc(tip))
		// a box whose right edge is a tooth
		fmt.Fprintf(&d.b, `<path class="b" d="M%.1f %.1fh%.1fl10 %.1fv%.1fh%.1fz"/>`, x, y, w-10, 10.0, h-10, -w)
		tx := x + 14
		if s := signs[p.Kind]; s != "" {
			fmt.Fprintf(&d.b, `<path class="g" d="%s" transform="translate(%.1f %.1f)"/>`, s, x+18, y+h/2)
			tx = x + 32
		}
		fmt.Fprintf(&d.b, `<text x="%.1f" y="%.1f">%s</text>`, tx, y+h/2+4.5, esc(name))
		if p.Once {
			fmt.Fprintf(&d.b, `<text class="m" x="%.1f" y="%.1f">once</text>`, x+14, y+h-5)
		}
		if p.Undo {
			fmt.Fprintf(&d.b, `<path class="g" d="M4-3H-3a3 3 0 0 0 0 6H3M-1-6l-3 3 3 3" transform="translate(%.1f %.1f) scale(.8)"/>`, x+w-16, y+h-10)
		}
		d.b.WriteString(`</g>`)
		return
	}
	note := map[string]string{"all": "at the same time", "each": fmt.Sprintf("for each, %d at a time", p.Limit), "branch": "one of these", "loop": fmt.Sprintf("again, up to %d rounds", p.Limit)}[p.Kind]
	fmt.Fprintf(&d.b, `<g class="%s"><title>%s</title><rect class="f" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="5"/><text class="h" x="%.1f" y="%.1f">%s <tspan class="m">%s</tspan></text></g>`, cls, esc(tip), x, y, w, h, x+12, y+19, esc(name), esc(note))
	mid, cy := y+h/2, y+padY
	for _, way := range p.Ways {
		ww, wh := d.size(way.Parts)
		next, left := path+"/", x+padX+12
		if p.Kind == "branch" {
			next += way.Label + "/"
			lab := short(way.Label, 24)
			fmt.Fprintf(&d.b, `<text class="l" x="%.1f" y="%.1f">%s</text>`, left, cy+wh/2+4, esc(lab))
			d.line(x, mid, left-4, cy+wh/2)
			left += float64(len([]rune(lab)))*6.6 + 14
		} else {
			d.line(x, mid, left, cy+wh/2)
		}
		end := d.row(way.Parts, left, cy, wh, next)
		d.line(end, cy+wh/2, x+w, mid)
		_ = ww
		cy += wh + gapY
	}
	if p.Kind == "loop" {
		fmt.Fprintf(&d.b, `<path class="g" d="M5 0a5 5 0 1 1-1.5-3.6M4-7v4H0" transform="translate(%.1f %.1f)"/>`, x+w-18, y+15)
	}
}

// drawGraph draws a workflow, coloured by what the steps of a run have come to if status is not nil.
// A long workflow goes on in the next line.
func drawGraph(g pawl.Graph, status map[string]string) template.HTML {
	const wide = 1060.0
	d := &drawing{status: status}
	lines, w, width := [][]pawl.Part{}, 0.0, 40.0
	for _, p := range g.Parts {
		pw, _ := d.one(p)
		if len(lines) == 0 || w+gapX+pw > wide {
			lines, w = append(lines, nil), -gapX
		}
		w += gapX + pw
		width = max(width, w)
		lines[len(lines)-1] = append(lines[len(lines)-1], p)
	}
	if len(lines) == 0 {
		return ""
	}
	y, prev := 14.0, 0.0
	for i, ps := range lines {
		_, h := d.size(ps)
		mid := y + h/2
		if i > 0 { // from the end of the last line to the beginning of this one
			fmt.Fprintf(&d.b, `<path class="w" d="M%.1f %.1fh14V%.1fH16V%.1fh18"/>`, w, prev, y-13, mid)
		} else {
			fmt.Fprintf(&d.b, `<circle class="e" cx="8" cy="%.1f" r="5"/>`, mid)
			d.line(8, mid, 34, mid)
		}
		w = d.row(ps, 34, y, h, "")
		y, prev = y+h+26, mid
	}
	d.line(w, prev, w+22, prev)
	fmt.Fprintf(&d.b, `<circle class="e" cx="%.1f" cy="%.1f" r="5"/>`, w+26, prev)
	y -= 12
	return template.HTML(fmt.Sprintf(`<svg class="graph" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" role="img" aria-label="Drawing of the workflow">%s</svg>`, width+72, y, width+72, y, d.b.String()))
}

// statuses gives each place the status that matters most there.
func statuses(steps []Row) map[string]string {
	rank := map[string]int{"dropped": 1, "done": 2, "undone": 3, "late": 4, "retry": 5, "waiting": 6, "event": 6, "running": 7, "question": 8, "unknown": 9, "stuck": 10, "failed": 11}
	m := map[string]string{}
	for _, s := range steps {
		p, st := s.S("place"), s.S("status")
		if rank[st] > rank[m[p]] {
			m[p] = st
		}
		// the frame around a step was reached too
		for i := strings.LastIndex(p, "/"); i > 0; i = strings.LastIndex(p[:i], "/") {
			if _, ok := m[p[:i]]; !ok {
				m[p[:i]] = "in"
			}
		}
	}
	return m
}
