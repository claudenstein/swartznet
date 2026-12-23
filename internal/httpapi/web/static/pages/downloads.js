// downloads.js — the Downloads tab: live torrent list, add-magnet, per-row
// pause/resume/remove, indexing toggle, and a lazy per-file priority drawer.
import * as api from '../api.js';
import { el, clear, humanBytes, fmtRate, pct, shortHex, isHex40, badge, toast, emptyState, pieceBar, setPieceBar } from '../util.js';

const POLL_MS = 1000;

export function render(container) {
  const list = el('div', { class: 'dl-list' });
  const emptyCard = emptyState('No torrents yet', 'Paste a magnet link above, or create a torrent from a file or folder.');
  emptyCard.hidden = true;
  const errorLine = el('p', { class: 'error', role: 'alert' });
  errorLine.hidden = true;
  const expanded = new Set();     // infohashes whose file drawer is open
  const filesCache = new Map();   // infohash → files[]
  let timer = null, busy = false, stopped = false;

  const addRow = el('div', { class: 'add-row' }, [
    el('input', { type: 'text', id: 'magnet', 'aria-label': 'magnet link', placeholder: 'magnet:?xt=urn:btih:… (magnet URI)', class: 'grow' }),
    el('button', { class: 'btn primary', onclick: onAdd }, ['Add']),
    el('button', { class: 'btn', onclick: () => toggleCreate() }, ['Create torrent']),
  ]);

  async function onAdd() {
    const input = container.querySelector('#magnet');
    const uri = input.value.trim();
    if (!uri) { toast('enter a magnet URI', 'err'); return; }
    try {
      const r = await api.addTorrent(uri);
      input.value = '';
      toast('added ' + shortHex(r.infohash, 16), 'ok');
      await refresh();
    } catch (e) { toast(e.message, 'err'); }
  }

  // ---- create torrent (from a file/folder on the DAEMON machine) ----
  const cSrc = el('input', { type: 'text', placeholder: '/path/to/file-or-folder', class: 'grow' });
  const cOut = el('input', { type: 'text', placeholder: '/path/to/output.torrent', class: 'grow' });
  const cTrk = el('input', { type: 'text', placeholder: 'optional trackers (space or comma separated)', class: 'grow' });
  const cCmt = el('input', { type: 'text', placeholder: 'optional comment', class: 'grow' });
  const cPriv = el('input', { type: 'checkbox' });
  const cSign = el('input', { type: 'checkbox' });
  const cSeed = el('input', { type: 'checkbox' });
  cSeed.checked = true;
  const cSignLabel = el('label', {}, [cSign, ' Sign with my identity']);
  const createSubmit = el('button', { class: 'btn primary', onclick: onCreate }, ['Create']);
  const createForm = el('div', { class: 'create-form', hidden: true }, [
    el('div', { class: 'muted small' }, ['Paths are on the machine running the daemon (localhost) — the daemon does the hashing.']),
    el('div', { class: 'add-row' }, [el('span', { class: 'flabel' }, ['Source']), cSrc]),
    el('div', { class: 'add-row' }, [el('span', { class: 'flabel' }, ['Output']), cOut]),
    el('div', { class: 'add-row' }, [el('span', { class: 'flabel' }, ['Trackers']), cTrk]),
    el('div', { class: 'add-row' }, [el('span', { class: 'flabel' }, ['Comment']), cCmt]),
    el('div', { class: 'create-opts' }, [
      el('label', {}, [cPriv, ' Private (BEP-27: no DHT/PEX)']),
      cSignLabel,
      el('label', {}, [cSeed, ' Seed after creating']),
    ]),
    el('div', { class: 'add-row' }, [createSubmit, el('button', { class: 'btn', onclick: () => toggleCreate(false) }, ['Cancel'])]),
  ]);

  // Auto-derive the output path from the source, re-deriving on change unless the
  // user typed their own (matches the native GUI's create dialog).
  let lastDerived = '';
  cSrc.addEventListener('input', () => {
    if (cOut.value !== lastDerived) return;
    const s = cSrc.value.trim().replace(/[/\\]+$/, '');
    lastDerived = s ? s + '.torrent' : '';
    cOut.value = lastDerived;
  });

  let createOpen = false, signProbed = false;
  async function toggleCreate(open) {
    createOpen = open === undefined ? !createOpen : open;
    createForm.hidden = !createOpen;
    if (createOpen && !signProbed) {
      signProbed = true; // disable "Sign" when no identity is loaded
      try {
        const pk = (await api.getStatus()).publisher?.pubkey;
        if (!pk) { cSign.checked = false; cSign.disabled = true; cSignLabel.appendChild(el('span', { class: 'muted small' }, [' (no identity)'])); }
      } catch { /* leave enabled — the API fails closed on sign-without-identity */ }
    }
  }

  async function onCreate() {
    const root = cSrc.value.trim(), output = cOut.value.trim();
    if (!root || !output) { toast('source and output paths are required', 'err'); return; }
    createSubmit.disabled = true;
    const prev = createSubmit.textContent;
    createSubmit.textContent = 'Creating…';
    try {
      const r = await api.createTorrent({
        root, output,
        trackers: cTrk.value.split(/[\s,]+/).filter(Boolean),
        comment: cCmt.value.trim(),
        private: cPriv.checked, sign: cSign.checked, seed: cSeed.checked,
      });
      if (r.seed_error) {
        // Created, but the seed-in-place step failed — surface it as a warning.
        toast('created ' + shortHex(r.infohash, 16) + ' but seeding failed: ' + r.seed_error, 'err');
      } else {
        toast('created ' + shortHex(r.infohash, 16) + (r.seeded ? ' — seeding' : ''), 'ok');
      }
      cSrc.value = ''; cOut.value = ''; cTrk.value = ''; cCmt.value = ''; cPriv.checked = false; lastDerived = '';
      toggleCreate(false);
      await refresh();
    } catch (e) { toast(e.message, 'err'); }
    finally { createSubmit.disabled = false; createSubmit.textContent = prev; }
  }

  async function rowAction(fn, label) {
    try { await fn(); await refresh(); toast(label + ' ok', 'ok'); }
    catch (e) { toast(e.message, 'err'); }
  }

  async function toggleFiles(ih) {
    if (expanded.has(ih)) { expanded.delete(ih); }
    else {
      expanded.add(ih);
      try { filesCache.set(ih, (await api.getFiles(ih)).files || []); }
      catch (e) { toast(e.message, 'err'); expanded.delete(ih); }
    }
    await refresh();
  }

  async function setPrio(ih, index, priority) {
    try {
      await api.setFilePriority(ih, index, priority);
      filesCache.set(ih, (await api.getFiles(ih)).files || []);
      await refresh();
    } catch (e) { toast(e.message, 'err'); }
  }

  // ---- keyed, in-place rows ----------------------------------------------
  // The list is PATCHED, never rebuilt: every row (and every file line in an open
  // drawer) is a long-lived element keyed by infohash / file index, so a click,
  // an open <select> dropdown or a focused control survives the 1 s poll.
  const rows = new Map(); // infohash → row object (see makeRow)

  function makeFileLine(ih, f) {
    const tdPath = el('td', { class: 'mono' });
    const tdSize = el('td', { class: 'num' });
    const tdPct = el('td', { class: 'num' });
    const sel = el('select', { class: 'prio', 'aria-label': 'priority' });
    for (const p of ['none', 'normal', 'high']) sel.appendChild(el('option', { value: p }, [p]));
    sel.addEventListener('change', () => setPrio(ih, f.index, sel.value));
    const tr = el('tr', {}, [tdPath, tdSize, tdPct, el('td', {}, [sel])]);
    return {
      tr,
      update(file) {
        f = file;
        tdPath.textContent = file.display_path || file.path;
        tdSize.textContent = humanBytes(file.length);
        tdPct.textContent = pct(file.progress);
        // A dropdown the user is working in is never touched.
        if (document.activeElement !== sel && sel.value !== file.priority) sel.value = file.priority;
      },
    };
  }

  function makeDrawer(ih) {
    const tbody = el('tbody', {});
    const empty = el('tr', {}, [el('td', { colspan: 4 }, ['(no files yet)'])]);
    const lines = new Map(); // file index → line
    const node = el('div', { class: 'drawer' }, [
      el('table', { class: 'files' }, [
        el('thead', {}, [el('tr', {}, [el('th', {}, ['File']), el('th', { class: 'num' }, ['Size']),
          el('th', { class: 'num' }, ['%']), el('th', {}, ['Priority'])])]),
        tbody,
      ]),
    ]);
    return {
      node,
      update(files) {
        const seen = new Set();
        files.forEach((f, i) => {
          seen.add(f.index);
          let line = lines.get(f.index);
          if (!line) { line = makeFileLine(ih, f); lines.set(f.index, line); }
          line.update(f);
          if (tbody.children[i] !== line.tr) tbody.insertBefore(line.tr, tbody.children[i] || null);
        });
        for (const [idx, line] of lines) if (!seen.has(idx)) { line.tr.remove(); lines.delete(idx); }
        if (!files.length) tbody.replaceChildren(empty);
        else if (empty.parentNode) empty.remove();
      },
    };
  }

  function makeRow(ih) {
    let cur = null; // latest snapshot, read by the handlers
    const title = el('div', { class: 'row-title', title: ih });
    const badges = el('div', { class: 'row-badges' });
    const bar = pieceBar(0);
    const meta = el('div', { class: 'row-meta' });
    const pauseBtn = el('button', { class: 'btn', onclick: () => rowAction(
      () => (cur.paused ? api.resumeTorrent(ih) : api.pauseTorrent(ih)), cur.paused ? 'resume' : 'pause') });
    const idxBtn = el('button', { class: 'btn', onclick: () => rowAction(() => api.setIndexing(ih, !cur.indexing), 'indexing') });
    const rmBtn = el('button', { class: 'btn danger', onclick: () => onRemove(ih) }, ['Remove']);
    const filesBtn = el('button', { class: 'btn link', onclick: () => toggleFiles(ih) });
    const root = el('div', { class: 'torrent' }, [
      el('div', { class: 'row-head' }, [title, badges]),
      bar, meta,
      el('div', { class: 'row-controls' }, [pauseBtn, idxBtn, rmBtn, filesBtn]),
    ]);
    let drawer = null, badgeSig = '';
    return {
      el: root,
      update(t) {
        cur = t;
        root.className = 'torrent ' + (t.status || '') + (t.paused ? ' paused' : '');
        const name = t.name || shortHex(ih, 16);
        if (title.textContent !== name) title.textContent = name;
        const b = [badge(t.status, t.status)];
        if (t.queued) b.push(badge('queued', 'queued'));
        if (t.signed_by) b.push(badge('✓ ' + shortHex(t.signed_by, 8), t.trusted_publisher ? 'trusted' : ''));
        if (t.indexing) b.push(badge(`idx ${t.indexed_files || 0}/${t.files || 0}`, 'idx'));
        const sig = b.map((x) => x.className + x.textContent).join('|');
        if (sig !== badgeSig) { badgeSig = sig; badges.replaceChildren(...b); }
        setPieceBar(bar, t.progress);
        meta.textContent = `${humanBytes(t.bytes_completed)} / ${humanBytes(t.size)} · ${pct(t.progress)} · ` +
          `${t.active_peers} peer(s) · ↓ ${fmtRate(t.download_rate)}  ↑ ${fmtRate(t.upload_rate)}`;
        pauseBtn.textContent = t.paused ? 'Resume' : 'Pause';
        idxBtn.textContent = t.indexing ? 'Unindex' : 'Index';
        const open = expanded.has(ih);
        filesBtn.textContent = open ? '▾ files' : '▸ files';
        if (open) {
          if (!drawer) { drawer = makeDrawer(ih); root.appendChild(drawer.node); }
          drawer.update(filesCache.get(ih) || []);
        } else if (drawer) { drawer.node.remove(); drawer = null; }
      },
    };
  }

  async function onRemove(ih) {
    // Two-step so Cancel on the first prompt truly aborts (files on disk are
    // always kept either way; the second prompt only chooses index forgetting).
    if (!confirm('Remove this torrent?\n\nThe downloaded files on disk are always kept.')) return;
    const forget = confirm('Also forget its search-index entries?\n\nOK = forget the index docs · Cancel = keep them.');
    await rowAction(() => api.removeTorrent(ih, forget), 'remove');
  }

  async function refresh() {
    if (busy) return;
    busy = true;
    try {
      const r = await api.getTorrents();
      const torrents = r.torrents || [];
      // Open drawers follow the download: refetch their files on every poll.
      await Promise.all(torrents.filter((t) => expanded.has(t.infohash)).map(async (t) => {
        try { filesCache.set(t.infohash, (await api.getFiles(t.infohash)).files || []); } catch { /* keep the last list */ }
      }));
      if (stopped) return;
      errorLine.hidden = true;
      emptyCard.hidden = torrents.length > 0;
      const live = new Set();
      torrents.forEach((t, i) => {
        live.add(t.infohash);
        let row = rows.get(t.infohash);
        if (!row) { row = makeRow(t.infohash); rows.set(t.infohash, row); }
        row.update(t);
        if (list.children[i] !== row.el) list.insertBefore(row.el, list.children[i] || null);
      });
      for (const [ih, row] of rows) if (!live.has(ih)) { row.el.remove(); rows.delete(ih); expanded.delete(ih); filesCache.delete(ih); }
    } catch (e) {
      errorLine.textContent = 'Failed to load: ' + e.message;
      errorLine.hidden = false;
    } finally { busy = false; }
  }

  clear(container).append(addRow, createForm, errorLine, emptyCard, list);

  return {
    // Guard against a tab switch that calls stop() while the initial refresh()
    // is still in flight: without the flag, the interval would be created after
    // stop() ran and leak forever.
    async start() { await refresh(); if (stopped) return; timer = setInterval(refresh, POLL_MS); },
    stop() { stopped = true; clearInterval(timer); timer = null; },
  };
}
