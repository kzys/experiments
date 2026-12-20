const collator = new Intl.Collator("en", { numeric: true });

// text returns what a cell is sorted by: its data-sort attribute, or else its
// text without a unit.
function text(cell) {
  return cell.dataset.sort ?? cell.textContent.trim().replace(/(%| min| s)$/, "");
}

// makeSortable lets the reader sort a table by clicking on the headers in its
// first row. Columns of numbers, and those with the class "n", start with the
// largest value. Empty cells count as 0 among numbers.
export function makeSortable(table) {
  const [head, ...rows] = table.rows;
  if (rows.length < 2) return;
  [...head.cells].forEach((th, column) => {
    const button = document.createElement("button");
    button.type = "button";
    button.append(...th.childNodes);
    th.append(button);
    button.addEventListener("click", () => {
      const keyed = rows.map((row) => ({ row, key: text(row.cells[column]) }));
      const numeric = keyed.every(({ key }) => !Number.isNaN(Number(key)));
      const compare = numeric ? (a, b) => a.key - b.key : (a, b) => collator.compare(a.key, b.key);
      const first = numeric || th.classList.contains("n") ? "descending" : "ascending";
      const other = first === "descending" ? "ascending" : "descending";
      const order = th.ariaSort === first ? other : first;
      keyed.sort(order === "ascending" ? compare : (a, b) => compare(b, a));
      for (const cell of head.cells) cell.ariaSort = null;
      th.ariaSort = order;
      head.after(...keyed.map(({ row }) => row));
    });
  });
}

for (const table of document.querySelectorAll("table")) makeSortable(table);
