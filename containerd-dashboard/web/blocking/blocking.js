import { makeSortable } from "../sort.js";
import { day, html, jobsTable, loadData, minutes, percent, runTitle, showTips, svg, ticks, withRun, withTip } from "./jobs.js";

const $ = (id) => document.getElementById(id);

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

try {
  showData(await loadData());
  showTips();
  $("status").hidden = true;
  $("app").hidden = false;
} catch (e) {
  $("status").textContent = `Could not load the data: ${e.message}`;
  throw e;
}
