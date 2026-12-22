// A short browser smoke test of the GitHub sync icon and popover, and of moving
// PRs back from the card menus. Run by scripts/browser.sh, which starts a
// sandbox syncing with a fake GitHub:
//
//   node scripts/browser.js PRQ_URL FAKE_GITHUB_URL
//
// States come from the real engine, driven through the fake GitHub's
// /_fake/ endpoints. Plain Node and Playwright only: no test framework, no
// npm dependencies.
"use strict";
const { chromium } = require("playwright");

const [base, gh] = process.argv.slice(2);
if (!base || !gh) {
  console.error("usage: node scripts/browser.js PRQ_URL FAKE_GITHUB_URL");
  process.exit(2);
}

// ---------- helpers ----------

async function http(method, url, body) {
  const res = await fetch(url, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${url}: ${res.status} ${text}`);
  return text ? JSON.parse(text) : null;
}
const prq = (method, path, body) => http(method, base + path, body);
const fake = (path, body) => http("POST", gh + "/_fake/" + path, body);

function eq(got, want, what) {
  if (got !== want) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function waitUntil(what, fn, ms = 5000) {
  const end = Date.now() + ms;
  for (;;) {
    if (await fn()) return;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await sleep(50);
  }
}

// setState puts the server in one sync state, through the real engine.
async function setState(name) {
  await prq("PUT", "/api/config", { sync: true });
  const mode = { ok: "", error: "unauthorized" }[name];
  await fake("fail", { mode });
  const st = await prq("POST", "/api/sync/run");
  eq(st.state, name, `state after setState(${name})`);
}

let browser;
async function openPage() {
  const page = await (await browser.newContext({ viewport: { width: 1280, height: 800 } })).newPage();
  await page.goto(base + "/");
  await page.waitForSelector("#sync:not([hidden])");
  return page;
}

const popOpen = (page) => page.$eval("#sync-pop", (el) => !el.hidden);
const active = (page) => page.evaluate(() => document.activeElement && document.activeElement.id);

// keyboardOpen tabs onto the icon, which opens the popover from the keyboard.
async function keyboardOpen(page) {
  await page.focus("#chart-link");
  await page.keyboard.press("Tab");
  eq(await active(page), "sync-btn", "focus after Tab from the analytics link");
  await waitUntil("popover to open on focus", () => popOpen(page));
}

function rgb(hex) {
  hex = hex.trim().replace("#", "");
  const n = parseInt(hex, 16);
  return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})`;
}

// ---------- tests ----------

const tests = [];
const test = (name, fn) => tests.push({ name, fn });

for (const [state, cssVar, label] of [["ok", "--ok", "on"], ["error", "--err", "error"]]) {
  test(`icon colour for ${state}`, async () => {
    await setState(state);
    const page = await openPage();
    eq(await page.getAttribute("#sync", "data-state"), state, "data-state");
    const [dot, want] = await page.$eval(".sync-dot", (d, v) =>
      [getComputedStyle(d).backgroundColor, getComputedStyle(document.documentElement).getPropertyValue(v)], cssVar);
    eq(dot, rgb(want), `dot colour for ${state}`);
    eq(await page.getAttribute("#sync-btn", "aria-label"), "GitHub sync: " + label, "icon name");
    await page.context().close();
  });
}

test("hover opens the popover and it stays open moving into it", async () => {
  const page = await openPage();
  const b = await (await page.$("#sync-btn")).boundingBox();
  await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2);
  await waitUntil("popover to open on hover", () => popOpen(page));
  const p = await (await page.$("#sync-pop")).boundingBox();
  await page.mouse.move(p.x + p.width / 2, p.y + p.height / 2, { steps: 25 });
  await sleep(600);
  eq(await popOpen(page), true, "open after moving into it");
  await page.context().close();
});

test("keyboard: focus opens it, Space toggles without closing it or losing focus, Escape closes", async () => {
  await setState("ok");
  const page = await openPage();
  await keyboardOpen(page);
  await page.keyboard.press("Tab");
  eq(await active(page), "sync-toggle", "focus on the switch");
  await page.keyboard.press("Space");
  await waitUntil("the save", async () => (await page.getAttribute("#sync-toggle", "aria-disabled")) === "false");
  eq(await page.getAttribute("#sync-toggle", "aria-checked"), "false", "switch after Space");
  eq((await prq("GET", "/api/config")).sync, false, "saved sync");
  eq(await active(page), "sync-toggle", "focus after the toggle");
  eq(await popOpen(page), true, "popover open after the toggle");
  await page.keyboard.press("Escape");
  eq(await popOpen(page), false, "open after Escape");
  eq(await active(page), "sync-btn", "focus after Escape");
  await page.context().close();
});

// The sandbox never checks for updates, so the summary is rewritten in the
// browser to say a release is out (or to try a link that is not prq's).
async function openWithUpdate(update) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  await context.route("**/api/summary*", async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    body.update = update;
    await route.fulfill({ response: res, json: body });
  });
  const page = await context.newPage();
  await page.goto(base + "/");
  await page.waitForSelector("#sync:not([hidden])");
  return page;
}

test("update icon: hidden with no release, links to the release notes with one", async () => {
  let page = await openPage();
  eq(await page.$eval("#update-link", (a) => a.hidden), true, "hidden in the sandbox");
  await page.context().close();

  const url = "https://github.com/thakreyn/prq/releases/tag/v9.0.0";
  page = await openWithUpdate({ enabled: true, current: "v0.3.0", latest: "v9.0.0", url, available: true });
  await waitUntil("the update icon", () => page.$eval("#update-link", (a) => !a.hidden));
  eq(await page.getAttribute("#update-link", "href"), url, "href");
  eq(await page.getAttribute("#update-link", "target"), "_blank", "target");
  eq(await page.getAttribute("#update-link", "aria-label"), "prq v9.0.0 is available (you have v0.3.0). Open the release notes", "label");
  // Tab still goes from the analytics link to the sync icon.
  await keyboardOpen(page);
  await page.context().close();

  page = await openWithUpdate({ enabled: true, current: "v0.3.0", latest: "v9.0.0", url: "https://evil.example/x", available: true });
  await sleep(300);
  eq(await page.$eval("#update-link", (a) => a.hidden), true, "hidden for a link that is not prq's");
  await page.context().close();
});

// addPR adds a PR on a host sync ignores and moves it through actions.
let added = 0;
async function addPR(...actions) {
  const n = ++added;
  const pr = await prq("POST", "/api/prs", { link: `https://review.test/${n}`, title: `Browser test ${n}` });
  for (const a of actions) await prq("POST", `/api/prs/${pr.id}/${a}`);
  return pr;
}

const inLane = (page, lane, id) => page.$(`#lane-${lane} [data-id="${id}"]:not(.leaving)`);

// choose opens the "..." menu of a PR in a lane and clicks an item.
// Scrolling closes an open menu, so the scroll to the card has to be over first.
async function choose(page, lane, id, label) {
  const more = page.locator(`#lane-${lane} [data-id="${id}"] [aria-label="More actions"]`);
  await more.evaluate((el) => new Promise((settled) => {
    el.scrollIntoView({ block: "center", inline: "center" });
    requestAnimationFrame(() => requestAnimationFrame(settled));
  }));
  await more.click();
  await page.click(`#menu button:text-is("${label}")`);
}

for (const [lane, actions] of [["reviewing", ["pick"]], ["waiting", ["pick", "comment"]]]) {
  test(`a PR in ${lane} goes back to the queue`, async () => {
    const pr = await addPR(...actions);
    const page = await openPage();
    await choose(page, lane, pr.id, "Back to queue");
    await waitUntil("the card in the queue", () => inLane(page, "queued", pr.id));
    eq(!!(await inLane(page, lane, pr.id)), false, `card still in ${lane}`);
    eq((await prq("GET", `/api/prs/${pr.id}`)).status, "queued", "saved status");
    await page.context().close();
  });
}

for (const [label, lane, status] of [
  ["Back to queue", "queued", "queued"],
  ["Back to reviewing", "reviewing", "reviewing"],
  ["Back to waiting on author", "waiting", "waiting_on_author"],
]) {
  test(`a dropped PR: ${label}`, async () => {
    const pr = await addPR();
    const page = await openPage();
    await choose(page, "queued", pr.id, "Drop");
    await waitUntil("the PR in the dropped list", () => inLane(page, "dropped", pr.id));
    await page.click("#dropped summary");
    await choose(page, "dropped", pr.id, label);
    await waitUntil(`the card in ${lane}`, () => inLane(page, lane, pr.id));
    eq(!!(await inLane(page, "dropped", pr.id)), false, "still in the dropped list");
    eq((await prq("GET", `/api/prs/${pr.id}`)).status, status, "saved status");
    await page.context().close();
  });
}

test("a PR sent back to the head of a full queue is in view", async () => {
  const pr = await addPR("pick");
  await prq("PATCH", `/api/prs/${pr.id}`, { priority: 0 });
  const page = await openPage();
  await choose(page, "reviewing", pr.id, "Back to queue");
  await waitUntil("the card in the queue", () => inLane(page, "queued", pr.id));
  await waitUntil("the card in view", async () => {
    const [card, row] = await page.$eval(`#lane-queued [data-id="${pr.id}"]`, (c) =>
      [c.getBoundingClientRect().left, c.parentNode.getBoundingClientRect().left]);
    return card >= row;
  });
  await page.context().close();
});

test("a completed PR goes back to the queue", async () => {
  const pr = await addPR("pick", "done");
  const page = await openPage();
  await choose(page, "done", pr.id, "Back to queue");
  await waitUntil("the card in the queue", () => inLane(page, "queued", pr.id));
  await page.context().close();
});

// ---------- run ----------

(async () => {
  browser = await chromium.launch();
  let failed = 0;
  for (const t of tests) {
    const start = Date.now();
    try {
      await t.fn();
      console.log(`  ok    ${t.name} (${Date.now() - start}ms)`);
    } catch (e) {
      failed++;
      console.log(`  FAIL  ${t.name}: ${e.message}`);
    }
  }
  await browser.close();
  if (failed) {
    console.log(`${failed} of ${tests.length} browser test(s) failed`);
    process.exit(1);
  }
  console.log(`${tests.length} browser tests passed`);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
