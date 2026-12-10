package progress

import "sync"

// Layers adds up the per-layer progress of a Docker image pull (the JSON
// lines of POST /images/create) into one report: bytes downloaded and then
// extracted, over twice the layers' sizes. The total stays unknown until
// every layer that needs downloading has said how large it is, so the bar
// never runs backwards when a late layer starts.
type Layers struct {
	mu     sync.Mutex
	m      *Meter
	layers map[string]*layer
	order  []string
}

type layer struct {
	total, down, extract int64
	skip                 bool // already on the node
	done                 bool // pull complete
}

// NewLayers reports to m (label and unit are set here).
func NewLayers(m *Meter) *Layers {
	return &Layers{m: m, layers: map[string]*layer{}}
}

// Update takes one status line of the pull: the layer id, its status and the
// progressDetail numbers (0 when absent).
func (l *Layers) Update(id, status string, current, total int64) {
	if l == nil || l.m == nil || id == "" {
		return
	}
	switch status {
	case "Pulling fs layer", "Waiting", "Downloading", "Verifying Checksum", "Download complete",
		"Extracting", "Pull complete", "Already exists":
	default:
		return // "Pulling from <name>" carries the tag as its id; not a layer
	}
	l.mu.Lock()
	ly, ok := l.layers[id]
	if !ok {
		ly = &layer{}
		l.layers[id] = ly
		l.order = append(l.order, id)
	}
	switch status {
	case "Already exists":
		ly.skip = true
	case "Downloading":
		if total > 0 {
			ly.total = total
		}
		ly.down = current
	case "Verifying Checksum", "Download complete":
		ly.down = ly.total
	case "Extracting":
		ly.down = ly.total
		if total > 0 && ly.total == 0 {
			ly.total = total
		}
		ly.extract = current
	case "Pull complete":
		ly.down, ly.extract, ly.done = ly.total, ly.total, true
	}
	var done, sum int64
	known, extracting := true, false
	for _, id := range l.order {
		ly := l.layers[id]
		if ly.skip {
			continue
		}
		if ly.total == 0 && !ly.done {
			known = false
		}
		done += ly.down + ly.extract
		sum += 2 * ly.total
		if ly.extract > 0 {
			extracting = true
		}
	}
	label := "Downloading the image"
	if extracting {
		label = "Unpacking the image"
	}
	l.m.SetLabel(label)
	if known {
		l.m.SetTotal(sum)
	} else {
		l.m.SetTotal(0)
	}
	l.mu.Unlock()
	l.m.Set(done)
}

// Finish reports the pull as complete.
func (l *Layers) Finish() {
	if l == nil {
		return
	}
	l.m.Finish()
}
