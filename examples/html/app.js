const MODES = {
  markdown: {
    artifactType: "application/vnd.dossier.artifact.v1",
    layerType: "application/vnd.oci.image.layer.v1.tar+gzip",
    note: "Server-side goldmark GFM + rewritten relative links + sidebar tree"
  },
  mermaid: {
    artifactType: "application/vnd.dossier.artifact.v1",
    layerType: "text/vnd.mermaid",
    note: "Embedded wrapper HTML loading Mermaid ESM + toggleable source"
  },
  html: {
    artifactType: "application/vnd.dossier.artifact.v1",
    layerType: "application/vnd.oci.image.layer.v1.tar+gzip",
    note: "Sandboxed iframe pointing to /_raw/... with relative CSS/JS assets"
  },
  image: {
    artifactType: "application/vnd.dossier.artifact.v1",
    layerType: "image/svg+xml",
    note: "Centered viewer with checkerboard backdrop and sandboxed raw SVG"
  }
};

function selectMode(mode) {
  const info = MODES[mode];
  if (!info) return;
  document.getElementById("artifact-type").textContent = info.artifactType;
  document.getElementById("layer-type").textContent = info.layerType;
  document.getElementById("render-note").textContent = info.note;

  document.querySelectorAll(".tab").forEach((btn) => {
    btn.classList.toggle("active", btn.dataset.mode === mode);
  });
}

document.querySelectorAll(".tab").forEach((btn) => {
  btn.addEventListener("click", () => selectMode(btn.dataset.mode));
});

let count = 0;
const countEl = document.getElementById("count");
document.getElementById("inc-btn").addEventListener("click", () => {
  count += 1;
  countEl.textContent = String(count);
});
document.getElementById("dec-btn").addEventListener("click", () => {
  count -= 1;
  countEl.textContent = String(count);
});

selectMode("markdown");
