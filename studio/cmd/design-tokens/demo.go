package main

import "strings"

func GenerateDemoHTML(css string) string {
	return strings.Replace(demoHTMLTemplate, "__STUDIO_TOKENS_CSS__", css, 1)
}

const demoHTMLTemplate = `<!doctype html>
<html lang="en" data-accent="cobalt" data-theme="light" data-font-size="default">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>InferYard Studio · Design Tokens Prototype Kit</title>
<style>
__STUDIO_TOKENS_CSS__

.shell { max-width: 1120px; margin: 0 auto; padding: var(--space-inset-page); display: flex; flex-direction: column; gap: var(--space-rel-section); }
.topbar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--space-rel-group); }
.topbar-title { font-size: var(--type-header-title); font-weight: 600; margin: 0; }
.controls { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-rel-tight); }
.seg { display: inline-flex; padding: var(--space-inset-control-y); border-radius: var(--radius-control); background: var(--color-sunken); border: 1px solid var(--color-border-subtle); gap: var(--space-rel-atomic); }
.seg button { border: 0; background: transparent; color: var(--color-fg-secondary); font: inherit; font-size: var(--type-caption); font-weight: 600; padding: var(--space-inset-control-y) var(--space-inset-control-compact); border-radius: var(--radius-sm); cursor: pointer; }
.seg button[aria-pressed="true"] { background: var(--color-surface); color: var(--color-fg-primary); box-shadow: var(--shadow-xs); }
.sec-label { font-size: var(--type-caption); font-weight: 600; color: var(--color-fg-secondary); margin: 0 0 var(--space-rel-tight) 0; }
.row { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-rel-tight); }
.stack { display: flex; flex-direction: column; gap: var(--space-rel-group); }
.grid-3 { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: var(--space-rel-group); }
.grid-4 { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: var(--space-rel-group); }
.surface-box { padding: var(--space-inset-surface); min-height: 76px; display: flex; flex-direction: column; justify-content: space-between; }
.muted { color: var(--color-fg-secondary); font-size: var(--type-caption); }
.tertiary { color: var(--color-fg-tertiary); font-size: var(--type-shell-detail); }
.kpi-val { font-size: var(--type-metric-large); font-weight: 700; line-height: 1.15; }
.swatches { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: var(--space-rel-tight); }
.swatch { height: 28px; border-radius: var(--radius-sm); border: 1px solid var(--color-border-subtle); }
@media (max-width: 820px) { .grid-3, .grid-4 { grid-template-columns: 1fr; } }
</style>
</head>
<body>
<main class="shell">
  <header class="topbar">
    <div>
      <h1 class="topbar-title">InferYard Studio Design Tokens</h1>
      <div class="muted">Exported directly from <code>studio/internal/design</code></div>
    </div>
    <div class="controls">
      <div class="seg" data-control="accent" role="group" aria-label="Accent">
        <button data-val="cobalt" aria-pressed="true">Cobalt</button>
        <button data-val="indigo" aria-pressed="false">Indigo</button>
        <button data-val="teal" aria-pressed="false">Teal</button>
        <button data-val="terracotta" aria-pressed="false">Terracotta</button>
        <button data-val="mono" aria-pressed="false">Mono</button>
      </div>
      <div class="seg" data-control="theme" role="group" aria-label="Theme">
        <button data-val="light" aria-pressed="true">Light</button>
        <button data-val="dark" aria-pressed="false">Dark</button>
      </div>
      <div class="seg" data-control="font-size" role="group" aria-label="Font Size">
        <button data-val="smaller" aria-pressed="false">XS</button>
        <button data-val="small" aria-pressed="false">S</button>
        <button data-val="default" aria-pressed="true">M</button>
        <button data-val="large" aria-pressed="false">L</button>
        <button data-val="larger" aria-pressed="false">XL</button>
      </div>
    </div>
  </header>

  <section>
    <h2 class="sec-label">KPI Strip &amp; Surfaces</h2>
    <div class="grid-3">
      <div class="iy-card">
        <div class="muted">Decode Throughput</div>
        <div class="kpi-val iy-tnum">72.4 <span class="muted">tok/s</span></div>
        <div class="tertiary">Canvas &rarr; Surface &middot; Elevation XS</div>
      </div>
      <div class="iy-card">
        <div class="muted">Active Services</div>
        <div class="kpi-val iy-tnum">2 <span class="muted">running</span></div>
        <div class="tertiary">Local Apple Silicon &middot; 12.4 GiB</div>
      </div>
      <div class="iy-card">
        <div class="muted">Benchmark Score</div>
        <div class="kpi-val iy-tnum">108 <span class="muted">/ 120</span></div>
        <div class="tertiary">zh-core &middot; studio.json v3</div>
      </div>
    </div>
  </section>

  <section>
    <h2 class="sec-label">Surface Hierarchy</h2>
    <div class="grid-4">
      <div class="iy-canvas surface-box" style="border:1px dashed var(--color-border-default);border-radius:var(--radius-surface)"><strong>Canvas</strong><span class="tertiary">--color-canvas</span></div>
      <div class="iy-sunken surface-box"><strong>Sunken</strong><span class="tertiary">--color-sunken</span></div>
      <div class="iy-card surface-box"><strong>Surface (Card)</strong><span class="tertiary">--color-surface</span></div>
      <div class="iy-floating surface-box"><strong>Elevated (Floating)</strong><span class="tertiary">--color-elevated</span></div>
    </div>
  </section>

  <section>
    <h2 class="sec-label">Tactile Buttons (SM / MD / LG)</h2>
    <div class="iy-card stack">
      <div class="row">
        <button class="iy-btn iy-btn-sm iy-btn-primary">Primary SM</button>
        <button class="iy-btn iy-btn-sm iy-btn-secondary">Secondary SM</button>
        <button class="iy-btn iy-btn-sm iy-btn-tertiary">Tertiary SM</button>
        <button class="iy-btn iy-btn-sm iy-btn-ghost">Ghost SM</button>
      </div>
      <div class="row">
        <button class="iy-btn iy-btn-primary">Start Model</button>
        <button class="iy-btn iy-btn-secondary">Secondary</button>
        <button class="iy-btn iy-btn-tertiary">Tertiary</button>
        <button class="iy-btn iy-btn-ghost">Ghost</button>
        <button class="iy-btn iy-btn-quiet-danger">Stop</button>
        <button class="iy-btn iy-btn-danger">Delete</button>
        <button class="iy-btn iy-btn-solid-danger">Confirm Stop</button>
        <button class="iy-btn iy-btn-link">Learn more</button>
      </div>
      <div class="row">
        <button class="iy-btn iy-btn-lg iy-btn-primary">Primary LG</button>
        <button class="iy-btn iy-btn-lg iy-btn-secondary">Secondary LG</button>
        <button class="iy-btn iy-btn-lg iy-btn-tertiary">Tertiary LG</button>
        <button class="iy-btn iy-btn-primary" disabled>Disabled</button>
        <button class="iy-btn iy-btn-secondary" disabled>Disabled</button>
      </div>
    </div>
  </section>

  <section>
    <h2 class="sec-label">Semantic Badges &amp; Chart Palette</h2>
    <div class="iy-card stack">
      <div class="row">
        <span class="iy-badge">Neutral</span>
        <span class="iy-badge iy-badge-active">Active</span>
        <span class="iy-badge iy-badge-info">Info</span>
        <span class="iy-badge iy-badge-success">Success</span>
        <span class="iy-badge iy-badge-warning">Warning</span>
        <span class="iy-badge iy-badge-danger">Danger</span>
      </div>
      <div class="swatches">
        <div class="swatch" style="background:var(--color-chart-1)"></div>
        <div class="swatch" style="background:var(--color-chart-2)"></div>
        <div class="swatch" style="background:var(--color-chart-3)"></div>
        <div class="swatch" style="background:var(--color-chart-4)"></div>
        <div class="swatch" style="background:var(--color-chart-5)"></div>
        <div class="swatch" style="background:var(--color-chart-6)"></div>
      </div>
    </div>
  </section>

  <section>
    <h2 class="sec-label">Danger Section</h2>
    <div class="iy-danger-section topbar">
      <div>
        <div style="font-weight:600">Reset Workspace Artifacts</div>
        <div class="muted">Destructive controls stay isolated inside <code>.iy-danger-section</code>.</div>
      </div>
      <button class="iy-btn iy-btn-quiet-danger">Clear Cache</button>
    </div>
  </section>
</main>
<script>
document.querySelectorAll('.seg').forEach((group) => {
  const attr = 'data-' + group.dataset.control;
  group.addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-val]');
    if (!btn) return;
    document.documentElement.setAttribute(attr, btn.dataset.val);
    group.querySelectorAll('button').forEach((b) => b.setAttribute('aria-pressed', String(b === btn)));
  });
});
</script>
</body>
</html>
`
