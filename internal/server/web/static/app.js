/* simcap telemetry dashboard charts.
   Categorical color: clubs are assigned palette slots in fixed bag order
   (never cycled); a 9th+ club renders muted and leans on its text label.
   All chrome colors come from CSS custom properties so light/dark stay in
   sync with the validated palette. */
"use strict";

(function () {
  const BAG_ORDER = ["DR","3W","4W","5W","7W","2H","3H","4H","5H",
    "2I","3I","4I","5I","6I","7I","8I","9I","PW","GW","SW","LW","PT"];

  function cssVar(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }
  function seriesColors() {
    return [1,2,3,4,5,6,7,8].map(i => cssVar(`--series-${i}`));
  }

  // Fixed club→color assignment: bag order over the clubs present in this
  // document. Stable for a given bag, never rank-based.
  function clubColorMap() {
    const present = new Set();
    document.querySelectorAll("[data-club]").forEach(el => {
      const c = el.dataset.club;
      if (c) present.add(c.toUpperCase());
    });
    // Pages without chips (e.g. trends) enumerate clubs in a select.
    document.querySelectorAll("#trend-club option").forEach(o => {
      if (o.value) present.add(o.value.toUpperCase());
    });
    const ordered = [...present].sort((a, b) => {
      const ia = BAG_ORDER.indexOf(a), ib = BAG_ORDER.indexOf(b);
      return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib) || a.localeCompare(b);
    });
    const colors = seriesColors();
    const map = new Map();
    ordered.forEach((c, i) => map.set(c, i < colors.length ? colors[i] : cssVar("--muted")));
    return map;
  }

  let CLUB_COLORS = new Map();
  function clubColor(club) {
    return CLUB_COLORS.get((club || "").toUpperCase()) || cssVar("--muted");
  }

  function paintChips(root) {
    (root || document).querySelectorAll(".clubchip").forEach(el => {
      el.style.background = clubColor(el.dataset.club);
    });
  }

  /* ---------- tooltip ---------- */
  function makeTooltip(container) {
    const tt = document.createElement("div");
    tt.className = "viz-tooltip";
    tt.style.display = "none";
    container.appendChild(tt);
    return {
      show(html, x, y) {
        tt.innerHTML = html;
        tt.style.display = "block";
        const cw = container.clientWidth;
        const w = tt.offsetWidth, h = tt.offsetHeight;
        let left = x + 14, top = y - h - 10;
        if (left + w > cw) left = x - w - 14;
        if (top < 0) top = y + 14;
        tt.style.left = left + "px";
        tt.style.top = top + "px";
      },
      hide() { tt.style.display = "none"; },
    };
  }

  /* ---------- dispersion scatter (SVG) ---------- */
  function renderDispersion() {
    const holder = document.getElementById("dispersion");
    const dataEl = document.getElementById("dispersion-data");
    if (!holder || !dataEl) return;
    holder.innerHTML = "";
    let shots;
    try { shots = JSON.parse(dataEl.textContent); } catch { return; }
    if (!shots || !shots.length) {
      holder.innerHTML = '<p class="dim">No shots with ball data.</p>';
      return;
    }

    const pts = shots.map(s => ({
      ...s,
      x: s.carry * Math.sin(s.hla * Math.PI / 180),
      y: s.carry,
    }));

    const W = Math.max(holder.clientWidth || 640, 320), H = 420;
    const m = { top: 16, right: 18, bottom: 34, left: 46 };
    const iw = W - m.left - m.right, ih = H - m.top - m.bottom;

    const maxAbsX = Math.max(15, ...pts.map(p => Math.abs(p.x))) * 1.1;
    const maxY = Math.max(...pts.map(p => p.y)) * 1.08;
    const minY = Math.max(0, Math.min(...pts.map(p => p.y)) * 0.85);
    const sx = v => m.left + (v + maxAbsX) / (2 * maxAbsX) * iw;
    const sy = v => m.top + (1 - (v - minY) / (maxY - minY)) * ih;

    const grid = cssVar("--grid"), baseline = cssVar("--baseline"),
          muted = cssVar("--muted"), surface = cssVar("--surface-1");

    const NS = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(NS, "svg");
    svg.setAttribute("viewBox", `0 0 ${W} ${H}`);

    const el = (name, attrs, parent) => {
      const n = document.createElementNS(NS, name);
      for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
      (parent || svg).appendChild(n);
      return n;
    };
    const label = (x, y, text, anchor) => {
      const t = el("text", { x, y, fill: muted, "font-size": "11", "text-anchor": anchor || "middle" });
      t.textContent = text;
      return t;
    };

    // Horizontal gridlines + carry labels.
    const yStep = maxY - minY > 120 ? 50 : 25;
    for (let v = Math.ceil(minY / yStep) * yStep; v <= maxY; v += yStep) {
      el("line", { x1: m.left, x2: W - m.right, y1: sy(v), y2: sy(v), stroke: grid, "stroke-width": 1 });
      label(m.left - 8, sy(v) + 4, String(v), "end");
    }
    // Vertical gridlines + offline labels.
    const xStep = maxAbsX > 40 ? 20 : 10;
    for (let v = -Math.floor(maxAbsX / xStep) * xStep; v <= maxAbsX; v += xStep) {
      const isCenter = v === 0;
      el("line", {
        x1: sx(v), x2: sx(v), y1: m.top, y2: H - m.bottom,
        stroke: isCenter ? baseline : grid, "stroke-width": isCenter ? 1.5 : 1,
      });
      label(sx(v), H - m.bottom + 16, isCenter ? "0" : (v > 0 ? `${v}R` : `${-v}L`));
    }
    label(W / 2, H - 4, "offline (yds)");
    const yl = label(14, H / 2, "carry (yds)");
    yl.setAttribute("transform", `rotate(-90 14 ${H / 2})`);

    const tooltip = makeTooltip(holder);
    pts.forEach(p => {
      const c = el("circle", {
        cx: sx(p.x), cy: sy(p.y), r: 4.5,
        fill: clubColor(p.club), stroke: surface, "stroke-width": 1.5,
      });
      c.style.cursor = "default";
      c.addEventListener("mouseenter", () => {
        c.setAttribute("r", 6);
        const rect = holder.getBoundingClientRect();
        const svgRect = svg.getBoundingClientRect();
        const px = svgRect.left - rect.left + (sx(p.x) / W) * svgRect.width;
        const py = svgRect.top - rect.top + (sy(p.y) / H) * svgRect.height;
        tooltip.show(
          `<div class="tt-title">#${p.n} · ${p.club || "?"}</div>` +
          `<div>${p.carry.toFixed(1)} yds carry, ${p.x > 0 ? p.x.toFixed(0) + " right" : (-p.x).toFixed(0) + " left"}</div>` +
          `<div class="tt-dim">${p.ball.toFixed(1)} mph · ${p.spin.toFixed(0)} rpm · HLA ${p.hla.toFixed(1)}°</div>`,
          px, py);
      });
      c.addEventListener("mouseleave", () => { c.setAttribute("r", 4.5); tooltip.hide(); });
    });

    holder.appendChild(svg);

    // Legend: identity is never color-alone — chips + text labels.
    const clubs = [...new Set(pts.map(p => (p.club || "?").toUpperCase()))].sort((a, b) => {
      const ia = BAG_ORDER.indexOf(a), ib = BAG_ORDER.indexOf(b);
      return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
    });
    if (clubs.length >= 2) {
      const ul = document.createElement("ul");
      ul.className = "legend";
      clubs.forEach(cl => {
        const li = document.createElement("li");
        li.innerHTML = `<span class="clubchip" data-club="${cl}"></span>${cl}`;
        ul.appendChild(li);
      });
      holder.appendChild(ul);
      paintChips(holder);
    }
  }

  /* ---------- club range strips ---------- */
  function renderRanges() {
    document.querySelectorAll(".range").forEach(elm => {
      const p25 = +elm.dataset.p25, p50 = +elm.dataset.p50, p75 = +elm.dataset.p75;
      const max = +elm.dataset.max || 1;
      elm.innerHTML = "";
      const track = document.createElement("div");
      track.className = "track";
      elm.appendChild(track);
      const band = document.createElement("div");
      band.className = "band";
      band.style.left = (p25 / max * 100) + "%";
      band.style.width = Math.max((p75 - p25) / max * 100, 0.8) + "%";
      band.style.background = clubColor(elm.dataset.club);
      elm.appendChild(band);
      const tick = document.createElement("div");
      tick.className = "tick";
      tick.style.left = `calc(${p50 / max * 100}% - 1px)`;
      elm.appendChild(tick);
    });
  }

  /* ---------- trends (uPlot) ---------- */
  let trendPlot = null;
  async function renderTrend() {
    const holder = document.getElementById("trend");
    const select = document.getElementById("trend-club");
    if (!holder || !select || typeof uPlot === "undefined") return;
    const club = select.value;
    if (!club) return;

    const resp = await fetch(`/api/v1/trend?club=${encodeURIComponent(club)}`);
    if (!resp.ok) return;
    const d = await resp.json();

    holder.innerHTML = "";
    if (trendPlot) { trendPlot.destroy(); trendPlot = null; }
    const title = document.getElementById("trend-title");
    if (title) title.textContent = `${club} — median carry by session`;
    const readout = document.getElementById("trend-readout");
    if (!d.times.length) {
      holder.innerHTML = '<p class="dim">No sessions with this club yet.</p>';
      if (readout) readout.innerHTML = "&nbsp;";
      return;
    }

    const color = clubColor(club);
    const opts = {
      width: Math.max(holder.clientWidth || 640, 320),
      height: 300,
      cursor: { points: { size: 10 } },
      legend: { show: false },
      scales: { x: { time: true } },
      axes: [
        { stroke: cssVar("--muted"), grid: { stroke: cssVar("--grid"), width: 1 }, ticks: { stroke: cssVar("--baseline") } },
        {
          stroke: cssVar("--muted"), grid: { stroke: cssVar("--grid"), width: 1 }, ticks: { stroke: cssVar("--baseline") },
          size: 64, values: (u, vals) => vals.map(v => v + " yds"),
        },
      ],
      series: [
        {},
        { stroke: color, width: 2, points: { show: true, size: 8, stroke: color, fill: cssVar("--surface-1") } },
      ],
      hooks: {
        setCursor: [u => {
          if (!readout) return;
          const i = u.cursor.idx;
          if (i == null) { readout.innerHTML = "&nbsp;"; return; }
          const dte = new Date(d.times[i] * 1000);
          readout.textContent =
            `${dte.toLocaleDateString(undefined, { month: "short", day: "numeric" })} · ` +
            `median ${d.medians[i].toFixed(1)} yds · ${d.counts[i]} shots`;
        }],
      },
    };
    trendPlot = new uPlot(opts, [d.times, d.medians], holder);
  }

  /* ---------- wiring ---------- */
  function renderAll() {
    CLUB_COLORS = clubColorMap();
    paintChips();
    renderDispersion();
    renderRanges();
    renderTrend();
  }

  document.addEventListener("DOMContentLoaded", () => {
    renderAll();
    const select = document.getElementById("trend-club");
    if (select) {
      select.addEventListener("change", () => {
        const url = new URL(window.location);
        url.searchParams.set("club", select.value);
        history.replaceState(null, "", url);
        renderTrend();
      });
    }
    // Repaint swapped-in htmx content (live feed rows, edited shot rows).
    document.body.addEventListener("htmx:afterSwap", e => {
      CLUB_COLORS = clubColorMap();
      paintChips(e.target);
    });
    // Dark/light flip: re-read CSS vars and redraw.
    window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", renderAll);
    let resizeTimer;
    window.addEventListener("resize", () => {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => { renderDispersion(); renderTrend(); }, 150);
    });
  });
})();
