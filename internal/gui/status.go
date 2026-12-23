package gui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/internal/daemon"
	"github.com/swartznet/swartznet/internal/engine"
	"github.com/swartznet/swartznet/internal/reputation"
)

const statusPollInterval = 2 * time.Second

// statusTab renders live node status. Every value comes from a Daemon/engine
// accessor — the GUI computes no state of its own.
type statusTab struct {
	content fyne.CanvasObject
	d       *daemon.Daemon
	summary *widget.Label
	graph   *throughput // fed by the Downloads poll, see App

	torrents, index, peers, dht *statTile
	network, publishing         *factGrid
	indexers                    *widget.Label
}

// statusView is one computed snapshot of the page, ready to paint.
type statusView struct {
	summary                     string
	torrents, index, peers, dht [2]string // value, detail
	network, publishing         []string  // values, in factGrid order
	indexers                    string
}

func newStatusTab(ctx context.Context, d *daemon.Daemon) *statusTab {
	st := &statusTab{d: d, summary: mutedLabel(""), graph: newThroughput()}
	st.torrents = newStatTile("Torrents", colText)
	st.index = newStatTile("Indexed documents", colLocal)
	st.peers = newStatTile("Peers that can search", colSwarm)
	st.dht = newStatTile("DHT nodes", colDHT)
	tiles := container.NewGridWithColumns(4, st.torrents, st.index, st.peers, st.dht)

	legend := container.NewBorder(nil, nil,
		container.NewHBox(dot(colAmber), captionText("Download"), dot(colMint), captionText("Upload")), st.graph.scale)
	st.network = newFactGrid("Discovery swarms", "Sharing peer addresses", "Capability mask")
	st.publishing = newFactGrid("Keywords published", "Hits published", "Records ready to sync")
	st.indexers = widget.NewLabel("")
	st.indexers.Wrapping = fyne.TextWrapBreak

	body := stackOf(
		tiles,
		section("Transfer rate, last 90 seconds", "", container.NewVBox(st.graph, legend)),
		container.NewGridWithColumns(2,
			section("Finding peers", "", flushLeft(st.network.root)),
			section("Publishing to the DHT", "", flushLeft(st.publishing.root))),
		section("Indexer reputation", "Marking results as good or spam moves these scores.", flushLeft(st.indexers)),
	)
	st.content = page("Status", st.summary, nil, container.NewVScroll(body))
	st.apply(st.collect())
	go st.pollLoop(ctx)
	return st
}

// captionText is captionLabel without truncation, for short fixed words.
func captionText(s string) *widget.Label {
	l := captionLabel(s)
	l.Truncation = fyne.TextTruncateOff
	return l
}

// factGrid is a fixed list of label/value lines.
type factGrid struct {
	root   *fyne.Container
	values []*widget.Label
}

func newFactGrid(names ...string) *factGrid {
	g := &factGrid{root: container.New(layout.NewCustomPaddedVBoxLayout(-6))}
	for _, n := range names {
		v := widget.NewLabelWithStyle("", fyne.TextAlignTrailing, fyne.TextStyle{Bold: true})
		g.values = append(g.values, v)
		g.root.Add(container.NewBorder(nil, nil, mutedLabel(n), v))
	}
	return g
}

func (g *factGrid) set(vals []string) {
	for i, v := range g.values {
		text := "–"
		if i < len(vals) {
			text = vals[i]
		}
		v.SetText(text)
	}
}

func (st *statusTab) pollLoop(ctx context.Context) {
	t := time.NewTicker(statusPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// Collect the (expensive) status OFF the Fyne UI thread — it calls
			// indexer.Stats(), a full-corpus scan under the index lock that can far
			// exceed a frame budget on a real corpus. Running it inside fyne.Do
			// would block ALL rendering/input and freeze the whole GUI every 2s.
			// Only the widget mutation goes on the UI thread.
			//
			// collect() touches the engine + index, so a tick that fired just
			// before onClose cancelled ctx must not run it against a daemon that
			// is mid-teardown (anacrolix nil-panics once the client is closed).
			// collect() itself guards on the engine closed state; the extra ctx
			// check inside fyne.Do keeps a late callback from posting to a
			// drained Fyne queue after Quit.
			if ctx.Err() != nil || (st.d.Eng != nil && st.d.Eng.IsClosed()) {
				return
			}
			view := st.collect()
			fyne.Do(func() {
				if ctx.Err() != nil {
					return
				}
				st.apply(view)
			})
		}
	}
}

func (st *statusTab) apply(v statusView) {
	st.summary.SetText(v.summary)
	st.torrents.set(v.torrents[0], v.torrents[1])
	st.index.set(v.index[0], v.index[1])
	st.peers.set(v.peers[0], v.peers[1])
	st.dht.set(v.dht[0], v.dht[1])
	st.network.set(v.network)
	st.publishing.set(v.publishing)
	st.indexers.SetText(v.indexers)
}

func (st *statusTab) collect() statusView {
	off := [2]string{"–", "unavailable"}
	if st.d == nil || st.d.Eng == nil || st.d.Eng.IsClosed() {
		return statusView{summary: "The engine is not running", torrents: off, index: off, peers: off, dht: off}
	}
	e := st.d.Eng
	v := statusView{summary: "Running"}
	if p := e.LocalPort(); p > 0 {
		v.summary = fmt.Sprintf("Running on port %d", p)
	}

	snaps := e.TorrentSnapshots()
	v.torrents = [2]string{strconv.Itoa(len(snaps)), torrentCounts(snaps)}

	// Local index (Layer L).
	switch idx := st.d.Idx; {
	case idx == nil:
		v.index = [2]string{"Off", "indexing is disabled"}
	default:
		if s, err := idx.Stats(); err == nil {
			v.index = [2]string{strconv.FormatUint(s.DocCount, 10), fmt.Sprintf("%d torrents, %d text parts, %s",
				s.TorrentCount, s.ContentCount, humanBytes(s.DirBytes))}
		} else {
			v.index = [2]string{"–", err.Error()}
		}
	}

	// Swarm (Layer S) and DHT routing.
	sw := e.SwarmSearch()
	v.peers = [2]string{strconv.Itoa(sw.CapablePeerCount()), fmt.Sprintf("of %d connected", sw.KnownPeers())}
	good, total := e.DHTRoutingTableSize()
	v.dht = [2]string{strconv.Itoa(good), fmt.Sprintf("responding, %d known", total)}

	// Capable-peer discovery (rendezvous + sn_peers PEX).
	swarms, gossip := len(e.RendezvousInfoHashes()), "No"
	if swarms > 0 {
		gossip = "Yes"
	}
	v.network = []string{strconv.Itoa(swarms), gossip, ltepwire.FormatHex(e.ServicesMask())}

	// Layer D publisher + reconciliation cache.
	ps, records := e.PublisherStatus(), "Off"
	if rc := e.RecordCache(); rc != nil {
		records = strconv.Itoa(rc.Len())
	}
	v.publishing = []string{strconv.Itoa(ps.TotalKeywords), strconv.Itoa(ps.TotalHits), records}

	v.indexers = reputationText(e.ReputationTracker())
	return v
}

// torrentCounts summarises states in a fixed order, skipping the empty ones.
func torrentCounts(snaps []engine.TorrentSnapshot) string {
	n := map[string]int{}
	for _, s := range snaps {
		n[s.Status]++
	}
	var parts []string
	for _, k := range []string{"downloading", "seeding", "queued", "paused", "metadata"} {
		if n[k] > 0 {
			label, _ := torrentState(k)
			parts = append(parts, fmt.Sprintf("%d %s", n[k], strings.ToLower(label)))
		}
	}
	if len(parts) == 0 {
		return "none added"
	}
	return strings.Join(parts, ", ")
}

const reputationRows = 5

func reputationText(tr *reputation.Tracker) string {
	if tr == nil {
		return "Reputation tracking is off."
	}
	snap := tr.Snapshot()
	if len(snap) == 0 {
		return "No indexers seen yet. They appear once a DHT search returns results."
	}
	var lines []string
	for i, r := range snap {
		if i == reputationRows {
			lines = append(lines, fmt.Sprintf("and %d more", len(snap)-reputationRows))
			break
		}
		lines = append(lines, fmt.Sprintf("%s   score %.3f   %d returned, %d good, %d spam",
			short16(string(r.PubKey)), r.Score, r.Counters.HitsReturned, r.Counters.HitsConfirmed, r.Counters.HitsFlagged))
	}
	return strings.Join(lines, "\n")
}
