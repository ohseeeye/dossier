// 1. Eating-style poll
const styleVerdicts = {
  typewriter: "Team Typewriter! Precision rows, crisp horizontal discipline, and an imaginary 'ding' at the end of every pass.",
  spiral: "Team Spiral! Smooth orbital efficiency, even butter distribution, and uninterrupted kernel-to-kernel flow."
};

document.querySelectorAll("[data-style]").forEach((btn) => {
  btn.addEventListener("click", () => {
    document.querySelectorAll("[data-style]").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    const result = document.getElementById("style-result");
    if (result) result.textContent = styleVerdicts[btn.dataset.style] || "";
  });
});

// 2. Interactive Cornhole Cancellation Scoreboard
const state = {
  scoreA: 0,
  scoreB: 0,
  rawA: 0,
  rawB: 0,
  frame: 1
};

const elScoreA = document.getElementById("score-a");
const elScoreB = document.getElementById("score-b");
const elRawA = document.getElementById("raw-a");
const elRawB = document.getElementById("raw-b");
const elStatus = document.getElementById("ch-status");

function renderBoard(msg) {
  if (elScoreA) elScoreA.textContent = String(state.scoreA);
  if (elScoreB) elScoreB.textContent = String(state.scoreB);
  if (elRawA) elRawA.textContent = String(state.rawA);
  if (elRawB) elRawB.textContent = String(state.rawB);
  if (elStatus && msg) elStatus.textContent = msg;
}

document.querySelectorAll("[data-team]").forEach((btn) => {
  btn.addEventListener("click", () => {
    const pts = Number(btn.dataset.pts || 0);
    if (btn.dataset.team === "a") {
      state.rawA = Math.min(12, state.rawA + pts);
    } else {
      state.rawB = Math.min(12, state.rawB + pts);
    }
    renderBoard(`Frame ${state.frame} in progress...`);
  });
});

document.getElementById("ch-commit")?.addEventListener("click", () => {
  const diff = state.rawA - state.rawB;
  let msg = `Frame ${state.frame}: Wash! Both teams canceled out.`;
  if (diff > 0) {
    state.scoreA += diff;
    msg = `Frame ${state.frame}: Team Kernel scores +${diff}!`;
  } else if (diff < 0) {
    state.scoreB += Math.abs(diff);
    msg = `Frame ${state.frame}: Team Cob scores +${Math.abs(diff)}!`;
  }
  state.rawA = 0;
  state.rawB = 0;
  state.frame += 1;

  if (state.scoreA >= 21) {
    msg = `Team Kernel wins ${state.scoreA}–${state.scoreB}! Cue the sweet corn!`;
  } else if (state.scoreB >= 21) {
    msg = `Team Cob wins ${state.scoreB}–${state.scoreA}! Cue the sweet corn!`;
  }
  renderBoard(msg);
});

document.getElementById("ch-reset")?.addEventListener("click", () => {
  state.scoreA = 0;
  state.scoreB = 0;
  state.rawA = 0;
  state.rawB = 0;
  state.frame = 1;
  renderBoard("Ready for frame 1!");
});

// 3. Comparison matrix filter
document.querySelectorAll("[data-filter]").forEach((btn) => {
  btn.addEventListener("click", () => {
    const mode = btn.dataset.filter;
    document.querySelectorAll("[data-filter]").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    document.querySelectorAll("#corn-table tbody tr").forEach((row) => {
      const match = mode === "all" || row.dataset.cat === mode;
      row.classList.toggle("hidden", !match);
    });
  });
});
