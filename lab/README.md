# Canary Lab (Origin Experiment)

This directory holds the original local Node.js canary-release experiment that started Holdpoint. It is separate from the Go CLI at the repository root.

In this lab, a local HTTP proxy sends every fifth request to a candidate service and holds traffic until 20 candidate responses arrive. If at least 10% returned HTTP 500 or higher, it aborts back to stable; otherwise it promotes the candidate.

Interactive replay: https://faizan00parvez.github.io/holdpoint/

## Run locally

Requires Node.js 22 or newer.

From the repository root:

```bash
node lab/run.mjs
node lab/build-demo.mjs
```

`run.mjs` records faulty and healthy trials to `lab/evidence/run.json`. `build-demo.mjs` reads `lab/demo.template.html` and `lab/evidence/run.json`, then regenerates `lab/holdpoint.html` and the GitHub Pages copy at `docs/index.html`.

Both scripts resolve paths relative to `lab/`, so they also work when run from inside this directory:

```bash
cd lab
node run.mjs
node build-demo.mjs
```
