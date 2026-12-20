import { makeSortable } from "../sort.js";

const $ = (id) => document.getElementById(id);
const minutes = (seconds) => (seconds / 60).toFixed(1);
const day = (date) => new Date(date).toLocaleDateString("en", { month: "short", day: "numeric", timeZone: "UTC" });
const runTitle = (run) => `${day(`${run.created.replace(" ", "T")}Z`)}, ${run.created.slice(11, 16)}: ${minutes(run.seconds)} min`;
const percent = (share) => `${100 * share}%`;

function html(tag, attributes, ...children) {
  const e = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value);
  e.append(...children);
  return e;
}

function svg(tag, attributes, ...children) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value);
  e.append(...children);
  return e;
}

// withTip makes an element show a text while the pointer is on it.
function withTip(element, text) {
  element.dataset.tip = text;
  return element;
}

// withRun makes a click on an element mark a run, given by its index.
function withRun(element, run) {
  element.dataset.run = run;
  return element;
}

// ticks returns round numbers of seconds from 0 to end, at most 8 or so.
function ticks(end) {
  const step = [1, 2, 5, 10, 20, 30, 60].map((m) => 60 * m).find((s) => end / s < 8) ?? 7200;
  return Array.from({ length: Math.floor(end / step) + 1 }, (_, i) => i * step);
}

function jobsTable({ runs, jobs, checksEnd }) {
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

// columns returns a chart with one column for each item, under a scale of
// minutes. draw returns the content of a column of the given place and width.
function columns(items, longest, label, draw) {
  const top = 1.02 * longest;
  const y = (seconds) => percent(1 - seconds / top);
  const chart = svg("svg", { role: "img", "aria-label": label }, ...ticks(top).map((t) => svg("line", { class: "grid", x1: 0, x2: "100%", y1: y(t), y2: y(t) })));
  const width = Math.min(1 / items.length, 0.02);
  items.forEach((item, i) => {
    const bar = (kind, from, to) => svg("rect", { class: kind, x: percent((i + 0.1) * width), width: percent(0.8 * width), y: y(to), height: percent((to - from) / top) });
    const hit = () => svg("rect", { class: "hit", x: percent(i * width), width: percent(width), y: 0, height: "100%" });
    chart.append(...draw(item, bar, hit));
  });
  return html("div", { class: "columns" }, html("div", { class: "scale", "aria-hidden": "true" }, ...ticks(top).map((t) => html("span", { style: `top: ${y(t)}` }, String(t / 60)))), chart);
}

function runsChart({ runs }, order) {
  const items = runs.map((run, index) => ({ run, index }));
  if (order === "length") items.sort((a, b) => b.run.seconds - a.run.seconds);
  return columns(items, Math.max(...runs.map((run) => run.seconds)), "How long each run took. The list of marked runs has the same times.", ({ run, index }, bar, hit) => {
    const bars = [];
    let at = 0;
    run.path.forEach((job, i) => {
      bars.push(bar("waited", at, at + job.waited));
      at += job.waited;
      bars.push(bar(i < run.path.length - 1 ? "checks" : "ran", at, at + job.seconds));
      at += job.seconds;
    });
    return [...bars, withRun(withTip(hit(), [runTitle(run), ...run.path.map((job) => `${job.name}: waited ${minutes(job.waited)} min, ran ${minutes(job.seconds)} min`)].join("\n")), index)];
  });
}

// mark shows where a run, given by its index, is in the table and the chart.
function mark(run) {
  for (const old of document.querySelectorAll("svg.mark")) old.remove();
  for (const dot of document.querySelectorAll(`#jobs [data-run="${run}"]`)) {
    dot.parentNode.append(svg("svg", { x: dot.getAttribute("cx"), y: 18, class: "mark" }, svg("path", { d: "M0 -6L6 0L0 6L-6 0z" })));
  }
  for (const column of document.querySelectorAll("#runs [data-run]")) column.classList.toggle("marked", column.dataset.run === String(run));
}

function macOSChart({ macOS: days, longWait }) {
  const long = days.reduce((n, d) => n + d.long, 0);
  const total = days.reduce((n, d) => n + d.jobs, 0);
  const limit = `more than ${longWait / 60} min`;
  const chart = columns(days, Math.max(60, ...days.map((d) => d.longest)), "The waits of each day. The table below has the same numbers.", (d, bar, hit) => (d.jobs === 0 ? [] : [
    bar("longest", 0, d.longest), bar("waited", 0, d.p90),
    withTip(hit(), `${day(d.date)}: ${d.jobs} jobs\nMedian ${minutes(d.median)} min, slowest 10% ${minutes(d.p90)} min or more, longest ${minutes(d.longest)} min\n${d.long} waited ${limit}`),
  ]));
  const table = html("table", {},
    html("tr", {}, html("th", {}, "Date (UTC)"), ...["Jobs", "Median", "90th percentile", "Longest", `Waited ${limit}`].map((name) => html("th", { class: "n" }, name))),
    ...days.filter((d) => d.jobs > 0).reverse().map((d) => html("tr", {}, html("td", {}, d.date),
      ...[d.jobs, minutes(d.median), minutes(d.p90), minutes(d.longest), d.long].map((n) => html("td", { class: "n" }, String(n))))));
  makeSortable(table);
  return [html("p", {}, `${long} of ${total} jobs waited ${limit} since ${day(days[0].date)}.`), chart, html("p", { class: "ends dates note" }, html("span", {}, day(days[0].date)), html("span", {}, day(days.at(-1).date))),
    html("details", {}, html("summary", {}, "Show as a table"), html("div", { class: "scroll" }, table))];
}

function describe(run) {
  const jobs = run.path.map((job) => `${job.name} ${job.waited > 60 ? `waited ${minutes(job.waited)} min for a machine and ` : ""}ran ${minutes(job.seconds)} min`);
  return [`${jobs.join(", then ")}. `, html("a", { href: `https://github.com/containerd/containerd/actions/runs/${run.id}` }, "See the run")];
}

function showData(data) {
  const { options, order } = document.forms;
  const picker = options.elements.run;
  const shown = () => data[options.elements.runs.value];
  const markPicked = () => {
    $("marked").replaceChildren(...describe(shown().runs[picker.value]));
    mark(picker.value);
  };
  const drawRuns = () => {
    $("runs").replaceChildren(runsChart(shown(), order.elements.order.value));
    mark(picker.value);
  };
  const drawAll = () => {
    const { runs } = shown();
    picker.replaceChildren(...runs.map((run, i) => new Option(`${runTitle(run)}${run.pull ? `, #${run.pull}` : ""}`, i)).reverse());
    order.hidden = runs.length === 0;
    if (runs.length === 0) {
      $("marked").textContent = "There are no such runs.";
      $("jobs").replaceChildren();
      $("runs").replaceChildren();
      return;
    }
    $("jobs").replaceChildren(jobsTable(shown()));
    drawRuns();
    markPicked(); // the latest run
  };
  options.addEventListener("change", (e) => (e.target === picker ? markPicked() : drawAll()));
  order.addEventListener("change", drawRuns);
  document.addEventListener("click", (e) => {
    if (e.target.dataset.run === undefined) return;
    picker.value = e.target.dataset.run;
    markPicked();
  });
  $("since").textContent = day(data.since);
  $("macos").replaceChildren(...macOSChart(data));
  drawAll();
}

document.addEventListener("pointermove", (e) => {
  const tip = $("tip");
  tip.hidden = !e.target.dataset?.tip;
  if (tip.hidden) return;
  tip.textContent = e.target.dataset.tip;
  tip.style.left = `${Math.max(Math.min(e.clientX + 14, innerWidth - tip.offsetWidth - 8), 0)}px`;
  tip.style.top = `${Math.min(e.clientY + 14, innerHeight - tip.offsetHeight - 8)}px`;
});

try {
  const resp = await fetch("data.json");
  if (!resp.ok) throw new Error(`data.json: ${resp.status}`);
  showData(await resp.json());
  $("status").hidden = true;
  $("app").hidden = false;
} catch (e) {
  $("status").textContent = `Could not load the data: ${e.message}`;
  throw e;
}
