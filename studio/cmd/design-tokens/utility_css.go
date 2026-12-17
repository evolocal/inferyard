package main

import "strings"

func writeUtilityStyles(b *strings.Builder) {
	b.WriteString(utilityCSS)
}

const utilityCSS = `@property --iy-btn-from {
  syntax: "<color>";
  inherits: false;
  initial-value: transparent;
}
@property --iy-btn-to {
  syntax: "<color>";
  inherits: false;
  initial-value: transparent;
}

*, *::before, *::after { box-sizing: border-box; }

body {
  margin: 0;
  font-family: var(--font-sans);
  font-size: var(--font-size-base);
  line-height: 1.45;
  color: var(--color-fg-primary);
  background: var(--color-canvas);
  -webkit-font-smoothing: antialiased;
}

.iy-tnum { font-variant-numeric: tabular-nums; }
.iy-canvas { background: var(--color-canvas); }
.iy-sunken {
  background: var(--color-sunken);
  border: 1px solid var(--color-border-subtle);
  border-radius: var(--radius-inset);
}
.iy-card {
  background: var(--color-surface);
  border: 1px solid var(--color-border-default);
  border-radius: var(--radius-surface);
  box-shadow: var(--shadow-xs);
  padding: var(--card-padding-y) var(--card-padding-x);
}
.iy-inset {
  background: var(--color-surface);
  border: 1px solid var(--color-border-subtle);
  border-radius: var(--radius-inset);
}
.iy-floating {
  background: var(--color-elevated);
  border: 1px solid var(--color-border-default);
  border-radius: var(--radius-floating);
  box-shadow: var(--shadow-md);
}
.iy-modal {
  background: var(--color-elevated);
  border: 1px solid var(--color-border-default);
  border-radius: var(--radius-modal);
  box-shadow: var(--shadow-lg);
}
.iy-danger-section {
  background: var(--color-surface);
  border: 1px solid var(--state-danger-border);
  border-radius: var(--radius-surface);
  padding: var(--card-padding-y) var(--card-padding-x);
}
.iy-divider { height: 1px; background: var(--color-border-subtle); border: 0; margin: 0; }

.iy-badge {
  display: inline-flex;
  align-items: center;
  gap: var(--space-rel-atomic);
  padding: var(--space-inset-micro-y) var(--space-inset-micro-x);
  border-radius: var(--radius-full);
  font-size: var(--type-shell-label);
  font-weight: 600;
  line-height: 1.4;
  border: 1px solid var(--state-neutral-border);
  background: var(--state-neutral-subtle-bg);
  color: var(--state-neutral-fg);
}
.iy-badge-active { border-color: var(--state-active-border); background: var(--state-active-subtle-bg); color: var(--state-active-fg); }
.iy-badge-info { border-color: var(--state-info-border); background: var(--state-info-subtle-bg); color: var(--state-info-fg); }
.iy-badge-success { border-color: var(--state-success-border); background: var(--state-success-subtle-bg); color: var(--state-success-fg); }
.iy-badge-warning { border-color: var(--state-warning-border); background: var(--state-warning-subtle-bg); color: var(--state-warning-fg); }
.iy-badge-danger { border-color: var(--state-danger-border); background: var(--state-danger-subtle-bg); color: var(--state-danger-fg); }

.iy-btn {
  --btn-u: var(--btn-md-u);
  --btn-arrow-size: var(--btn-md-arrow-size);
  --btn-arrow-gap: var(--btn-md-arrow-gap);
  --btn-arrow-nudge-x: var(--btn-md-arrow-nudge-x);
  --btn-underline-offset: var(--btn-md-underline-offset);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: var(--btn-md-gap);
  height: var(--btn-md-height);
  padding: 0 var(--btn-md-padding-x);
  border-radius: var(--btn-md-radius);
  font-family: inherit;
  font-size: var(--btn-md-font-size);
  font-weight: 600;
  line-height: 1;
  cursor: pointer;
  user-select: none;
  border: 1px solid transparent;
  background-color: transparent;
  background-image: linear-gradient(180deg, var(--iy-btn-from), var(--iy-btn-to));
  transition:
    transform var(--motion-btn-transform) var(--motion-ease-out),
    box-shadow var(--motion-btn-shadow) var(--motion-ease-out),
    --iy-btn-from var(--motion-btn-color) var(--motion-ease-out),
    --iy-btn-to var(--motion-btn-color) var(--motion-ease-out),
    border-color var(--motion-btn-color) var(--motion-ease-out),
    color var(--motion-btn-color) var(--motion-ease-out),
    text-decoration-color var(--motion-btn-color) var(--motion-ease-out);
}
.iy-btn:focus-visible { outline: 2px solid var(--color-border-focus); outline-offset: 1px; }
.iy-btn:disabled { opacity: 0.45; cursor: not-allowed; pointer-events: none; }
.iy-btn-sm {
  --btn-u: var(--btn-sm-u);
  --btn-arrow-size: var(--btn-sm-arrow-size);
  --btn-arrow-gap: var(--btn-sm-arrow-gap);
  --btn-arrow-nudge-x: var(--btn-sm-arrow-nudge-x);
  --btn-underline-offset: var(--btn-sm-underline-offset);
  height: var(--btn-sm-height);
  padding: 0 var(--btn-sm-padding-x);
  gap: var(--btn-sm-gap);
  font-size: var(--btn-sm-font-size);
  border-radius: var(--btn-sm-radius);
}
.iy-btn-lg {
  --btn-u: var(--btn-lg-u);
  --btn-arrow-size: var(--btn-lg-arrow-size);
  --btn-arrow-gap: var(--btn-lg-arrow-gap);
  --btn-arrow-nudge-x: var(--btn-lg-arrow-nudge-x);
  --btn-underline-offset: var(--btn-lg-underline-offset);
  height: var(--btn-lg-height);
  padding: 0 var(--btn-lg-padding-x);
  gap: var(--btn-lg-gap);
  font-size: var(--btn-lg-font-size);
  border-radius: var(--btn-lg-radius);
}
.iy-btn-icon { width: var(--btn-md-height); height: var(--btn-md-height); padding: 0; }

.iy-btn-primary { --iy-btn-from: var(--btn-primary-from); --iy-btn-to: var(--btn-primary-to); border-color: var(--btn-primary-border); color: var(--btn-primary-fg); box-shadow: var(--btn-primary-shadow); text-shadow: var(--btn-primary-text-shadow); }
.iy-btn-primary:hover { --iy-btn-from: var(--btn-primary-hover-from); --iy-btn-to: var(--btn-primary-hover-to); border-color: var(--btn-primary-hover-border); color: var(--btn-primary-hover-fg); box-shadow: var(--btn-primary-hover-shadow); }
.iy-btn-primary:active { --iy-btn-from: var(--btn-primary-active-from); --iy-btn-to: var(--btn-primary-active-to); border-color: var(--btn-primary-active-border); color: var(--btn-primary-active-fg); box-shadow: var(--btn-primary-active-shadow); transform: translateY(1px); }

.iy-btn-secondary { --iy-btn-from: var(--btn-secondary-from); --iy-btn-to: var(--btn-secondary-to); border-color: var(--btn-secondary-border); color: var(--btn-secondary-fg); box-shadow: var(--btn-secondary-shadow); text-shadow: var(--btn-secondary-text-shadow); }
.iy-btn-secondary:hover { --iy-btn-from: var(--btn-secondary-hover-from); --iy-btn-to: var(--btn-secondary-hover-to); border-color: var(--btn-secondary-hover-border); color: var(--btn-secondary-hover-fg); box-shadow: var(--btn-secondary-hover-shadow); }
.iy-btn-secondary:active { --iy-btn-from: var(--btn-secondary-active-from); --iy-btn-to: var(--btn-secondary-active-to); border-color: var(--btn-secondary-active-border); color: var(--btn-secondary-active-fg); box-shadow: var(--btn-secondary-active-shadow); transform: translateY(1px); }

.iy-btn-tertiary { --iy-btn-from: var(--btn-tertiary-from); --iy-btn-to: var(--btn-tertiary-to); border-color: var(--btn-tertiary-border); color: var(--btn-tertiary-fg); box-shadow: var(--btn-tertiary-shadow); text-shadow: var(--btn-tertiary-text-shadow); }
.iy-btn-tertiary:hover { --iy-btn-from: var(--btn-tertiary-hover-from); --iy-btn-to: var(--btn-tertiary-hover-to); border-color: var(--btn-tertiary-hover-border); color: var(--btn-tertiary-hover-fg); box-shadow: var(--btn-tertiary-hover-shadow); }
.iy-btn-tertiary:active { --iy-btn-from: var(--btn-tertiary-active-from); --iy-btn-to: var(--btn-tertiary-active-to); border-color: var(--btn-tertiary-active-border); color: var(--btn-tertiary-active-fg); box-shadow: var(--btn-tertiary-active-shadow); transform: translateY(1px); }

.iy-btn-ghost { --iy-btn-from: var(--btn-ghost-from); --iy-btn-to: var(--btn-ghost-to); border-color: var(--btn-ghost-border); color: var(--btn-ghost-fg); box-shadow: var(--btn-ghost-shadow); }
.iy-btn-ghost:hover { --iy-btn-from: var(--btn-ghost-hover-from); --iy-btn-to: var(--btn-ghost-hover-to); border-color: var(--btn-ghost-hover-border); color: var(--btn-ghost-hover-fg); box-shadow: var(--btn-ghost-hover-shadow); }
.iy-btn-ghost:active { --iy-btn-from: var(--btn-ghost-active-from); --iy-btn-to: var(--btn-ghost-active-to); border-color: var(--btn-ghost-active-border); color: var(--btn-ghost-active-fg); box-shadow: var(--btn-ghost-active-shadow); transform: translateY(1px); }

.iy-btn-link {
  background-image: none;
  background: transparent;
  border-color: transparent;
  box-shadow: none;
  padding: 0 var(--space-rel-atomic) 0 0;
  gap: var(--btn-arrow-gap);
  color: var(--btn-link-fg);
  text-decoration: underline;
  text-decoration-thickness: 1px;
  text-decoration-color: var(--btn-link-underline);
  text-underline-offset: var(--btn-underline-offset);
}
.iy-btn-link::after {
  content: "";
  display: inline-block;
  flex-shrink: 0;
  width: var(--btn-arrow-size);
  height: var(--btn-arrow-size);
  background-color: currentColor;
  -webkit-mask: url("data:image/svg+xml,%3Csvg%20xmlns='http://www.w3.org/2000/svg'%20viewBox='0%200%2024%2024'%20fill='none'%3E%3Cpath%20d='M3.3%2012L19.3%2012M14.3%207L19.3%2012L14.3%2017'%20stroke='%23000'%20stroke-width='2'%20stroke-linecap='round'%20stroke-linejoin='round'/%3E%3C/svg%3E") no-repeat center / contain;
  mask: url("data:image/svg+xml,%3Csvg%20xmlns='http://www.w3.org/2000/svg'%20viewBox='0%200%2024%2024'%20fill='none'%3E%3Cpath%20d='M3.3%2012L19.3%2012M14.3%207L19.3%2012L14.3%2017'%20stroke='%23000'%20stroke-width='2'%20stroke-linecap='round'%20stroke-linejoin='round'/%3E%3C/svg%3E") no-repeat center / contain;
  transition: transform var(--motion-btn-transform) var(--motion-ease-out);
}
.iy-btn-link:hover { color: var(--btn-link-hover-fg); text-decoration-color: var(--btn-link-hover-underline); }
.iy-btn-link:active { color: var(--btn-link-active-fg); text-decoration-color: var(--btn-link-active-underline); transform: translateY(1px); }
.iy-btn-link:hover::after,
.iy-btn-link:active::after { transform: translateX(var(--btn-arrow-nudge-x)); }

.iy-btn-danger { --iy-btn-from: var(--btn-danger-from); --iy-btn-to: var(--btn-danger-to); border-color: var(--btn-danger-border); color: var(--btn-danger-fg); box-shadow: var(--btn-danger-shadow); text-shadow: var(--btn-danger-text-shadow); }
.iy-btn-danger:hover { --iy-btn-from: var(--btn-danger-hover-from); --iy-btn-to: var(--btn-danger-hover-to); border-color: var(--btn-danger-hover-border); color: var(--btn-danger-hover-fg); box-shadow: var(--btn-danger-hover-shadow); }
.iy-btn-danger:active { --iy-btn-from: var(--btn-danger-active-from); --iy-btn-to: var(--btn-danger-active-to); border-color: var(--btn-danger-active-border); color: var(--btn-danger-active-fg); box-shadow: var(--btn-danger-active-shadow); transform: translateY(1px); }

.iy-btn-quiet-danger { --iy-btn-from: var(--btn-quiet-danger-from); --iy-btn-to: var(--btn-quiet-danger-to); border-color: var(--btn-quiet-danger-border); color: var(--btn-quiet-danger-fg); box-shadow: var(--btn-quiet-danger-shadow); text-shadow: var(--btn-quiet-danger-text-shadow); }
.iy-btn-quiet-danger:hover { --iy-btn-from: var(--btn-quiet-danger-hover-from); --iy-btn-to: var(--btn-quiet-danger-hover-to); border-color: var(--btn-quiet-danger-hover-border); color: var(--btn-quiet-danger-hover-fg); box-shadow: var(--btn-quiet-danger-hover-shadow); }
.iy-btn-quiet-danger:active { --iy-btn-from: var(--btn-quiet-danger-active-from); --iy-btn-to: var(--btn-quiet-danger-active-to); border-color: var(--btn-quiet-danger-active-border); color: var(--btn-quiet-danger-active-fg); box-shadow: var(--btn-quiet-danger-active-shadow); transform: translateY(1px); }

.iy-btn-solid-danger { --iy-btn-from: var(--btn-solid-danger-from); --iy-btn-to: var(--btn-solid-danger-to); border-color: var(--btn-solid-danger-border); color: var(--btn-solid-danger-fg); box-shadow: var(--btn-solid-danger-shadow); text-shadow: var(--btn-solid-danger-text-shadow); }
.iy-btn-solid-danger:hover { --iy-btn-from: var(--btn-solid-danger-hover-from); --iy-btn-to: var(--btn-solid-danger-hover-to); border-color: var(--btn-solid-danger-hover-border); color: var(--btn-solid-danger-hover-fg); box-shadow: var(--btn-solid-danger-hover-shadow); }
.iy-btn-solid-danger:active { --iy-btn-from: var(--btn-solid-danger-active-from); --iy-btn-to: var(--btn-solid-danger-active-to); border-color: var(--btn-solid-danger-active-border); color: var(--btn-solid-danger-active-fg); box-shadow: var(--btn-solid-danger-active-shadow); transform: translateY(1px); }

@media (prefers-reduced-motion: reduce) {
  :root {
    --motion-btn-transform: 0ms;
    --motion-btn-shadow: 0ms;
    --motion-btn-color: 0ms;
    --motion-page-duration: 0ms;
    --motion-sheet-duration: 0ms;
    --motion-panel-duration: 0ms;
    --motion-tooltip-duration: 0ms;
  }
  .iy-btn,
  .iy-btn-link::after {
    transition: none !important;
  }
  .iy-btn:active,
  .iy-btn-link:hover::after,
  .iy-btn-link:active::after {
    transform: none;
  }
}

@media (forced-colors: active) {
  :root,
  :root[data-theme],
  :root[data-accent],
  :root[data-accent][data-theme] {
    --scrollbar-thumb-width: 5px;
    --scrollbar-thumb: CanvasText;
    --scrollbar-hover: Highlight;
    --scrollbar-active: Highlight;
  }
  .iy-card,
  .iy-inset,
  .iy-sunken,
  .iy-floating,
  .iy-modal,
  .iy-badge,
  .iy-btn {
    forced-color-adjust: auto;
    border-color: CanvasText;
  }
  .iy-btn:focus-visible {
    outline: 2px solid Highlight;
  }
}
`
