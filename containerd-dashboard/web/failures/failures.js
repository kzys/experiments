import sqlite3InitModule from "../sqlite/index.mjs";
import { makeSortable } from "../sort.js";

const maxRows = 500;
const sources = { merge_queue: "Merge queue", merged_pr: "Merged PR", scheduled: "Scheduled", other_pr: "Other PR commit" };
const $ = (id) => document.getElementById(id);

async function openDB() {
  const [sqlite3, bytes] = await Promise.all([
    sqlite3InitModule(),
    fetch("../ci.db.gz").then((resp) => {
      if (!resp.ok) throw new Error(`ci.db.gz: ${resp.status}`);
      return new Response(resp.body.pipeThrough(new DecompressionStream("gzip"))).arrayBuffer();
    }),
  ]);
  const db = new sqlite3.oo1.DB();
  const p = sqlite3.wasm.allocFromTypedArray(bytes);
  db.checkRc(sqlite3.capi.sqlite3_deserialize(
    db.pointer, "main", p, bytes.byteLength, bytes.byteLength,
    sqlite3.capi.SQLITE_DESERIALIZE_FREEONCLOSE | sqlite3.capi.SQLITE_DESERIALIZE_READONLY,
  ));
  return db;
}

// table returns a table element. Cells are strings, numbers, null or nodes.
function table(columns, rows) {
  const t = document.createElement("table");
  const head = t.insertRow();
  for (const c of columns) {
    const th = document.createElement("th");
    th.textContent = c;
    head.append(th);
  }
  for (const row of rows) {
    const tr = t.insertRow();
    for (const cell of row) tr.insertCell().append(cell ?? "");
  }
  makeSortable(t);
  return t;
}

function link(href, text) {
  const a = document.createElement("a");
  a.href = href;
  a.textContent = text;
  return a;
}

// conditions maps each filter to its SQL condition on runs r and jobs j.
const conditions = {
  test: "EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id AND ? IN (t.test, t.subtest))",
  job: "j.name = ?",
  step: "coalesce(j.step, 'unknown') = ? AND NOT EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id)",
  source: "? IN (r.source, iif(r.source = 'other_pr', NULL, 'expected'))",
  workflow: "r.workflow = ?",
  base: "coalesce(r.base, 'unknown') = ?",
  from: "r.created_at >= ?",
  to: "r.created_at < ?",
};

function showFailures(db, filters) {
  const active = Object.keys(conditions).filter((name) => filters.get(name));
  // SQLite rejects an empty list for a query without parameters.
  const bind = active.length ? active.map((name) => filters.get(name)) : undefined;
  const from = `FROM jobs j JOIN runs r ON r.id = j.run_id
    WHERE ${["j.failed", ...active.map((name) => conditions[name])].join(" AND ")}`;
  const total = db.selectValue(`SELECT count(*) ${from}`, bind);
  const rows = db.selectArrays(`
    SELECT j.started_at, j.name, j.step, coalesce(r.base, 'unknown'), r.source, r.id, j.id,
      (SELECT group_concat(subtest, char(10)) FROM failed_tests t WHERE t.job_id = j.id)
    ${from} ORDER BY j.started_at DESC LIMIT ${maxRows}`, bind);

  $("count").textContent = `${total} failed job${total === 1 ? "" : "s"}`
    + (total > rows.length ? `, showing the latest ${rows.length}` : "");
  $("failures").replaceChildren(table(
    ["Started (UTC)", "Job", "Failed tests or step", "Branch", "Tested code"],
    rows.map(([started, job, step, base, source, runID, jobID, tests]) => {
      const what = document.createElement("div");
      what.className = "tests";
      what.textContent = tests ?? `Step: ${step ?? "unknown"}`;
      const log = link(`https://github.com/containerd/containerd/actions/runs/${runID}/job/${jobID}`, started.slice(0, 16));
      return [log, job, what, base, sources[source]];
    }),
  ));
}

function runQuery(db, sql) {
  $("error").textContent = "";
  $("result").replaceChildren();
  const columnNames = [];
  const rows = [];
  try {
    db.exec({
      sql, columnNames, rowMode: "array",
      callback: (row) => {
        rows.push(row);
        if (rows.length > maxRows) return false;
      },
    });
  } catch (e) {
    $("error").textContent = e.message;
    return;
  }
  if (rows.length > maxRows) {
    rows.pop();
    $("error").textContent = `Showing the first ${maxRows} rows.`;
  }
  $("result").append(table(columnNames, rows.map((row) => row.map((v) => (v === null ? null : String(v))))));
}

function setUpFilters(db) {
  const form = $("filters");
  const fill = (name, sql) => {
    form.elements[name].append(new Option("Any", ""), ...db.selectValues(sql).map((v) => new Option(v, v)));
  };
  fill("job", "SELECT DISTINCT name FROM jobs WHERE failed ORDER BY name");
  fill("step", `SELECT DISTINCT coalesce(step, 'unknown') FROM jobs j WHERE failed
    AND NOT EXISTS (SELECT 1 FROM failed_tests t WHERE t.job_id = j.id) ORDER BY 1`);
  fill("workflow", "SELECT DISTINCT workflow FROM runs ORDER BY 1");
  fill("base", "SELECT DISTINCT coalesce(base, 'unknown') FROM runs ORDER BY 1");
  $("tests").append(...db.selectValues("SELECT DISTINCT test FROM failed_tests ORDER BY test").map((v) => new Option(v, v)));

  for (const [name, value] of new URLSearchParams(location.search)) {
    if (!(name in conditions)) continue;
    const field = form.elements[name];
    field.value = value;
    if (field instanceof HTMLSelectElement && field.value !== value) {
      field.append(new Option(value, value, true, true)); // matches nothing, as it should
    }
  }
  // The address always holds the filters, so that it can be shared.
  const update = () => {
    const filters = new URLSearchParams([...new FormData(form)].filter(([, v]) => v));
    history.replaceState(null, "", filters.size ? `?${filters}` : location.pathname);
    showFailures(db, filters);
  };
  form.addEventListener("change", update);
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    update();
  });
  form.addEventListener("reset", () => setTimeout(update)); // after the fields are cleared
  update();
}

try {
  const db = await openDB();
  setUpFilters(db);
  $("schema").textContent = db.selectValues("SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL").join(";\n\n");
  $("query").addEventListener("submit", (e) => {
    e.preventDefault();
    runQuery(db, e.target.elements.sql.value);
  });
  $("status").hidden = true;
  $("app").hidden = false;
} catch (e) {
  $("status").textContent = `Could not load the database: ${e.message}`;
  throw e;
}
