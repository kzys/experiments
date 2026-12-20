// Fills the element with the ID "jobs" with the jobs of pull requests.

import { jobsTable, loadData, showTips } from "./jobs.js";

const jobs = document.getElementById("jobs");
if (jobs) {
  try {
    jobs.replaceChildren(jobsTable((await loadData()).pullRequests));
    showTips();
  } catch (e) {
    jobs.querySelector("[role=status]").textContent = `Could not load the data: ${e.message}`;
    throw e;
  }
}
