// A table of how long jobs took, and helpers for drawing charts like it.

import { makeSortable } from "../sort.js";

export const minutes = (seconds) => (seconds / 60).toFixed(1);
export const day = (date) => new Date(date).toLocaleDateString("en", { month: "short", day: "numeric", timeZone: "UTC" });
export const runTitle = (run) => `${day(`${run.created.replace(" ", "T")}Z`)}, ${run.created.slice(11, 16)}: ${minutes(run.seconds)} min`;
export const percent = (share) => `${100 * share}%`;

export function html(tag, attributes, ...children) {
  const e = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value);
  e.append(...children);
  return e;
}

export function svg(tag, attributes, ...children) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value);
  e.append(...children);
  return e;
}

// withTip makes an element show a text while the pointer is on it.
export function withTip(element, text) {
  element.dataset.tip = text;
  return element;
}

// withRun makes a click on an element mark a run, given by its index.
export function withRun(element, run) {
  element.dataset.run = run;
  return element;
}

// ticks returns round numbers of seconds from 0 to end, at most 8 or so.
export function ticks(end) {
  const step = [1, 2, 5, 10, 20, 30, 60].map((m) => 60 * m).find((s) => end / s < 8) ?? 7200;
  return Array.from({ length: Math.floor(end / step) + 1 }, (_, i) => i * step);
}

// jobsTable returns a table of the jobs of runs, with a dot for each run.
export function jobsTable({ runs, jobs, checksEnd }) {
  const start = (job) => (job.afterChecks ? checksEnd : 0);
  const end = 1.01 * Math.max(...jobs.map((job) => start(job) + job.worst));
  const x = (seconds) => percent(seconds / end);
  const lines = () => [
    ...ticks(end).map((t) => svg("line", { class: "grid", x1: x(t), x2: x(t), y1: 0, y2: "100%" })),
    svg("line", { class: "checks-end", x1: x(checksEnd), x2: x(checksEnd), y1: 0, y2: "100%" }),
  ];
  const axis = html("span", { class: "axis" }, html("span", { class: "hidden" }, "Time in minutes"), ...ticks(end).map((t) => html("span", { style: `left: ${x(t)}`, "aria-hidden": "true" }, String(t / 60))));
  const head = html("tr", {}, html("th", {}, "Job"), html("th", { class: "n plot" }, axis),
    ...["Best", "Median", "Worst", "Blocked"].map((name) => html("th", { class: "n" }, name)));

  const rows = jobs.map((job) => {
    const share = Math.round((100 * job.blocked) / job.times.length);
    const chart = svg("svg", { role: "img", "aria-label": `Best ${minutes(job.best)}, median ${minutes(job.median)}, worst ${minutes(job.worst)} minutes` }, ...lines(),
      svg("rect", { class: share >= 10 ? "bar often" : "bar", x: x(start(job)), width: x(job.median), y: 8, height: 20 }));
    job.times.forEach((t, i) => {
      const kind = !t.blocked ? "" : t.waited > t.seconds ? "waited" : "ran";
      const dot = svg("circle", { class: `dot ${kind}`, cx: x(start(job) + t.waited + t.seconds), cy: 10 + ((i * 7) % 17), r: 2.5 });
      chart.append(withRun(withTip(dot, `${runTitle(runs[t.run])}\n${t.name}\nWaited ${minutes(t.waited)} min, ran ${minutes(t.seconds)} min${t.blocked ? "\nBlocked this run" : ""}`), t.run));
    });
    chart.append(svg("line", { class: "median", x1: x(start(job) + job.median), x2: x(start(job) + job.median), y1: 6, y2: 30 }));
    return html("tr", {}, html("td", {}, share >= 10 ? html("b", {}, job.name) : job.name), html("td", { class: "plot", "data-sort": start(job) + job.median }, chart),
      ...[job.best, job.median, job.worst].map((s) => html("td", { class: "n" }, minutes(s))), html("td", { class: "n" }, `${share}%`));
  });
  const table = html("table", {}, head, ...rows);
  makeSortable(table);
  return table;
}

// loadData returns a Blocking, as in blocking.go.
export async function loadData() {
  const resp = await fetch(new URL("data.json", import.meta.url));
  if (!resp.ok) throw new Error(`data.json: ${resp.status}`);
  return resp.json();
}

// showTips shows the texts of withTip next to the pointer.
export function showTips() {
  const tip = html("div", { id: "tip", hidden: "" });
  document.body.append(tip);
  document.addEventListener("pointermove", (e) => {
    tip.hidden = !e.target.dataset?.tip;
    if (tip.hidden) return;
    tip.textContent = e.target.dataset.tip;
    tip.style.left = `${Math.max(Math.min(e.clientX + 14, innerWidth - tip.offsetWidth - 8), 0)}px`;
    tip.style.top = `${Math.min(e.clientY + 14, innerHeight - tip.offsetHeight - 8)}px`;
  });
}
