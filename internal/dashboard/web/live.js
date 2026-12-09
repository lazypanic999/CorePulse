// Live prediction panel. Reads /api/live/stream (Server-Sent Events) and falls
// back to polling /api/live. Display only: it never starts or stops anything.
(() => {
  const el = (selector) => document.querySelector(selector);
  const PRETTY = { normal: 'Normal', fault: 'Fault', 'pod_crash:amf': 'AMF pod crash', 'pod_crash:upf': 'UPF pod crash' };
  const pretty = (label) => PRETTY[label] || label || '—';
  const time = (value) => {
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? '' : new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }).format(date);
  };
  const percent = (x) => `${Math.round(x * 100)}%`;

  function scoreText(prediction, model) {
    const r = prediction.result;
    if (model.kind === 'autoencoder') return `reconstruction error ${r.score.toPrecision(3)}`;
    return `top score ${percent(r.score)}`;
  }

  function verdict(prediction) {
    if (!prediction.truth || !prediction.truth.label) return { text: 'Unlabeled', tone: '', title: prediction.truth?.source || 'No known label' };
    return prediction.correct
      ? { text: 'Match', tone: 'good', title: `Known label from ${prediction.truth.source}` }
      : { text: 'Wrong', tone: 'bad', title: `Known label from ${prediction.truth.source}` };
  }

  function outcome(text, tone, title) {
    const span = document.createElement('span');
    span.className = `outcome ${tone}`.trim();
    span.textContent = text;
    if (title) span.title = title;
    return span;
  }

  function renderModel(model) {
    const parts = [model.kind === 'mlp' ? 'MLP scenario classifier' : 'Normal-only autoencoder', model.file, `sha256 ${model.sha256.slice(0, 12)}…`, `${model.window_seconds}s trailing window`, `${model.feature_names.length} resource features`];
    el('#live-model').textContent = parts.filter(Boolean).join(' · ');
    el('#live-synthetic').hidden = !model.synthetic;
  }

  function renderLatest(status) {
    const p = status.latest;
    const box = el('#live-latest');
    box.hidden = !p;
    if (!p) return;
    const v = verdict(p);
    box.dataset.verdict = v.tone || 'unlabeled';
    el('#live-predicted').textContent = pretty(p.result.predicted);
    el('#live-score').textContent = scoreText(p, status.model);
    el('#live-truth').textContent = p.truth.label ? pretty(p.truth.label) : 'Not known';
    el('#live-truth-source').textContent = p.truth.label ? `from ${p.truth.source}` : p.truth.source;
    el('#live-verdict').replaceChildren(outcome(v.text, v.tone, v.title));
    el('#live-window').textContent = `Window ${time(p.window_start)}–${time(p.window_end)}, ${p.sample_count} sample${p.sample_count === 1 ? '' : 's'}`;
  }

  function renderStrip(history, labels) {
    const strip = el('#live-strip');
    strip.replaceChildren();
    for (const p of history) {
      const mark = document.createElement('span');
      const index = labels.indexOf(p.result.predicted);
      mark.className = 'live-mark';
      mark.dataset.class = String(index);
      mark.dataset.verdict = verdict(p).tone || 'unlabeled';
      mark.title = `${time(p.window_end)} · predicted ${pretty(p.result.predicted)} · ${p.truth.label ? `known ${pretty(p.truth.label)}` : 'unlabeled'}`;
      strip.append(mark);
    }
    const legend = el('#live-legend');
    legend.replaceChildren();
    labels.forEach((label, index) => {
      const item = document.createElement('span');
      const swatch = document.createElement('span');
      swatch.className = 'live-mark';
      swatch.dataset.class = String(index);
      item.append(swatch, ` ${pretty(label)}`);
      legend.append(item);
    });
  }

  function renderTable(history, model) {
    const body = el('#live-body');
    body.replaceChildren();
    for (const p of [...history].reverse().slice(0, 10)) {
      const row = document.createElement('tr');
      const td = (content) => { const cell = document.createElement('td'); cell.append(content); row.append(cell); };
      const v = verdict(p);
      td(time(p.window_end));
      td(pretty(p.result.predicted));
      td(scoreText(p, model));
      td(p.truth.label ? pretty(p.truth.label) : 'Unlabeled');
      td(outcome(v.text, v.tone, v.title));
      body.append(row);
    }
  }

  function renderSummary(summary) {
    if (!summary.labeled) {
      el('#live-summary').textContent = `${summary.predictions} prediction${summary.predictions === 1 ? '' : 's'} in this session, none during a labeled CorePulse run yet.`;
      return;
    }
    const wrong = Object.entries(summary.confusion).filter(([key]) => { const [t, p] = key.split('→'); return t !== p; });
    const misses = wrong.length ? ` Misses: ${wrong.map(([key, n]) => { const [t, p] = key.split('→'); return `${pretty(t)} seen as ${pretty(p)} ×${n}`; }).join(', ')}.` : '';
    el('#live-summary').textContent = `${summary.correct} of ${summary.labeled} labeled windows matched (${summary.predictions} predictions in this session).${misses} Consecutive windows overlap, so this is not an evaluation score.`;
  }

  function render(status) {
    const active = status.available;
    el('#live-active').hidden = !active;
    el('#live-empty').hidden = active;
    el('#live-state').textContent = status.message || '';
    el('#live-empty-message').textContent = status.message || '';
    el('#live').dataset.state = status.state;
    if (!active) return;
    renderModel(status.model);
    renderLatest(status);
    renderStrip(status.history, status.model.labels);
    renderTable(status.history, status.model);
    renderSummary(status.summary);
    el('#live-table').hidden = status.history.length === 0;
    el('#live-log').textContent = status.log_file ? `Every prediction is appended to ${status.log_file} with its features, model hash and known label.` : '';
  }

  async function poll() {
    try {
      const response = await fetch('/api/live', { cache: 'no-store' });
      if (response.ok) render(await response.json());
    } catch (_) { /* the overview banner already reports a dead server */ }
  }

  let pollTimer = null;
  function startPolling() {
    if (!pollTimer) pollTimer = setInterval(poll, 10000);
    poll();
  }

  if ('EventSource' in window) {
    const source = new EventSource('/api/live/stream');
    source.addEventListener('status', (event) => {
      clearInterval(pollTimer);
      pollTimer = null;
      el('#live-transport').textContent = 'Streaming';
      render(JSON.parse(event.data));
    });
    source.addEventListener('error', () => {
      el('#live-transport').textContent = 'Reconnecting';
      startPolling();
    });
  } else {
    startPolling();
  }
})();
