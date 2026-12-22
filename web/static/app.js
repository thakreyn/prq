// prq dashboard. Talks only to the same-origin JSON API in docs/API.md.
(function () {
  "use strict";

  var name = ""; // from GET /api/config
  var POLL_MS = 10000;
  var STORE_KEY = "prq.project";
  var DROPPED_DAYS = 30; // how far back the dropped list goes
  var IN_PROGRESS = ["reviewing", "waiting_on_author"];

  var state = {
    project: "",        // "" means all projects
    data: null,         // last successful load
    loading: false,
    queued: false,      // a refresh was requested while one was running
    menu: null,         // { anchor, kind, id }
    firstRender: true,
    pending: {}         // pr id -> true while a write is in flight
  };

  var $ = function (id) { return document.getElementById(id); };

  // ---------- small helpers ----------

  function el(tag, attrs, children) {
    var node = document.createElement(tag);
    if (attrs) {
      for (var k in attrs) {
        var v = attrs[k];
        if (v == null || v === false) continue;
        if (k === "class") node.className = v;
        else if (k === "text") node.textContent = v;
        else if (k.slice(0, 2) === "on") node.addEventListener(k.slice(2), v);
        else node.setAttribute(k, v === true ? "" : v);
      }
    }
    (children || []).forEach(function (c) {
      if (c == null || c === false) return;
      node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
    });
    return node;
  }

  function secondsSince(iso) {
    if (!iso) return null;
    return Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  }

  // Coarse human duration: 45s -> "<1m", 12m, 5h, 3d, 6w.
  function dur(sec) {
    if (sec == null || isNaN(sec)) return "";
    if (sec < 60) return "<1m";
    var m = Math.floor(sec / 60);
    if (m < 60) return m + "m";
    var h = Math.floor(m / 60);
    if (h < 48) return h + "h";
    var d = Math.floor(h / 24);
    if (d < 14) return d + "d";
    return Math.floor(d / 7) + "w";
  }

  // Finer duration for review times: 1h 20m, 2d 4h.
  function durFine(sec) {
    if (sec == null || isNaN(sec)) return "";
    var m = Math.round(sec / 60);
    if (m < 1) return "<1m";
    if (m < 60) return m + "m";
    var h = Math.floor(m / 60), rm = m % 60;
    if (h < 24) return rm ? h + "h " + rm + "m" : h + "h";
    var d = Math.floor(h / 24), rh = h % 24;
    return rh ? d + "d " + rh + "h" : d + "d";
  }

  function when(iso) {
    if (!iso) return "";
    var d = new Date(iso);
    return d.toLocaleString(undefined, { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  }

  function refOf(pr) {
    var r = pr.repo || "";
    if (pr.number != null) r += (r ? " " : "") + "#" + pr.number;
    return r;
  }

  function titleOf(pr) {
    return pr.title || refOf(pr) || pr.link;
  }

  function greeting() {
    var h = new Date().getHours();
    var part = h >= 5 && h < 12 ? "morning" : h >= 12 && h < 17 ? "afternoon" : "evening";
    return "Good " + part + (name ? ", " + name : "") + ".";
  }

  // ---------- greeting name: double-click (or Enter when focused) to edit ----------

  var editingName = false;
  var savingName = false;

  function showGreeting() {
    if (!editingName) $("greeting").textContent = greeting();
  }

  function loadName() {
    return api("GET", "/api/config").then(function (c) {
      name = (c && c.name) || "";
      showGreeting();
    }).catch(function () { /* keep the plain greeting */ });
  }

  // value: text to start with (after a failed save); defaults to the current name.
  function editName(value) {
    if (editingName || savingName) return;
    editingName = true;
    var h = $("greeting");
    var input = document.createElement("input");
    input.className = "name-input";
    input.type = "text";
    input.value = typeof value === "string" ? value : name;
    input.placeholder = "Your name";
    input.setAttribute("aria-label", "Your name for the greeting");
    h.textContent = "";
    h.appendChild(input);
    input.focus();
    input.select();

    var done = false;
    // refocus: put focus back on the greeting (Enter, Escape). Not on blur,
    // so Tab moves on to the next control as usual.
    function finish(save, refocus) {
      if (done) return;
      done = true;
      var next = input.value.trim();
      editingName = false;
      if (!save || next === name) {
        showGreeting();
        if (refocus) h.focus();
        return;
      }
      savingName = true;
      showGreeting();
      if (refocus) h.focus();
      api("PUT", "/api/config", { name: next }).then(function (c) {
        savingName = false;
        name = (c && c.name) || "";
        showGreeting();
        if (next) toast("Saved. Hi, " + name + ".");
        else if (name) toast("Saved name cleared. Using the default from -name / PRQ_NAME: " + name + ".");
        else toast("Name cleared.");
      }).catch(function (err) {
        savingName = false;
        toast(err.message || "Could not save the name.");
        editName(next); // keep what was typed so it can be fixed
      });
    }
    input.addEventListener("keydown", function (e) {
      if (e.key === "Enter") { e.preventDefault(); finish(true, true); }
      else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); finish(false, true); }
    });
    input.addEventListener("blur", function () { finish(true, false); });
  }

  // ---------- API ----------

  function api(method, path, body) {
    var opts = { method: method, headers: { "Accept": "application/json" } };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    return fetch(path, opts).then(function (res) {
      if (res.status === 204) return null;
      return res.text().then(function (text) {
        var json = null;
        try { json = text ? JSON.parse(text) : null; } catch (e) { /* not JSON */ }
        if (!res.ok) {
          var err = new Error((json && json.error) || ("Request failed (" + res.status + ")"));
          err.status = res.status;
          throw err;
        }
        return json;
      });
    });
  }

  function q(params) {
    var parts = [];
    for (var k in params) {
      if (params[k] != null && params[k] !== "") parts.push(k + "=" + encodeURIComponent(params[k]));
    }
    return parts.length ? "?" + parts.join("&") : "";
  }

  // ---------- project filter (URL hash first, then localStorage) ----------

  function readProject() {
    var m = /(?:^|[#&])project=([^&]*)/.exec(location.hash);
    if (m) return decodeURIComponent(m[1]);
    try { return localStorage.getItem(STORE_KEY) || ""; } catch (e) { return ""; }
  }

  function setProject(name) {
    if (name === state.project) return;
    state.project = name;
    try {
      if (name) localStorage.setItem(STORE_KEY, name);
      else localStorage.removeItem(STORE_KEY);
    } catch (e) { /* storage blocked */ }
    var hash = name ? "#project=" + encodeURIComponent(name) : "";
    if (location.hash !== hash) {
      history.replaceState(null, "", location.pathname + location.search + hash);
    }
    state.firstRender = true; // a filter change is a new view, not a transition
    refresh();
  }

  window.addEventListener("hashchange", function () {
    var p = readProject();
    if (p !== state.project) setProject(p);
  });

  // ---------- loading ----------

  function load() {
    var project = state.project;
    var syncEpoch = sync.epoch;
    var summaryP = api("GET", "/api/summary" + q({ project: project }));
    return Promise.all([
      summaryP,
      api("GET", "/api/prs" + q({ status: "queued,reviewing,waiting_on_author", project: project })),
      api("GET", "/api/projects"),
      // Latest state moves, to show how long an in-progress PR has sat in its lane.
      api("GET", "/api/events" + q({ type: "picked,commented,resumed", limit: 500 })).catch(function () { return { events: [] }; }),
      summaryP.then(function (s) {
        return api("GET", "/api/prs" + q({ status: "done", closed_since: s.week_start, project: project }));
      }),
      api("GET", "/api/prs" + q({
        status: "dropped", project: project,
        closed_since: new Date(Date.now() - DROPPED_DAYS * 86400000).toISOString()
      }))
    ]).then(function (r) {
      var since = {};
      (r[3].events || []).forEach(function (ev) {
        // newest first: keep the first one seen per PR
        if (!(ev.pr_id in since)) since[ev.pr_id] = ev.created_at;
      });
      var newestFirst = function (a, b) { return Date.parse(b.closed_at) - Date.parse(a.closed_at); };
      return {
        project: project,
        syncEpoch: syncEpoch,
        summary: r[0],
        open: r[1].prs || [],
        projects: r[2].projects || [],
        since: since,
        done: (r[4].prs || []).slice().sort(newestFirst),
        dropped: (r[5].prs || []).slice().sort(newestFirst)
      };
    });
  }

  function refresh() {
    if (state.loading) { state.queued = true; return Promise.resolve(); }
    state.loading = true;
    return load().then(function (data) {
      if (data.project !== state.project) return; // filter changed mid-flight
      state.data = data;
      clearOffline();
      render();
    }, function (err) {
      showOffline(err);
    }).then(function () {
      state.loading = false;
      if (state.queued) { state.queued = false; refresh(); }
    });
  }

  // ---------- rendering ----------

  function render() {
    var d = state.data;
    if (!d) return;
    // Never pull the floor out from under an open menu; render when it closes.
    if (state.menu) { state.deferred = true; return; }
    state.deferred = false;

    showGreeting();
    renderStats(d.summary);
    // Skip a sync status read before the last toggle or run, or during one:
    // it could put back the old position.
    if (!sync.busy && d.syncEpoch === sync.epoch) renderSync(d.summary.sync);
    renderUpdate(d.summary.update);
    renderFilter(d.projects);

    var queued = [], reviewing = [], waiting = [];
    d.open.forEach(function (pr) {
      if (pr.status === "queued") queued.push(pr);
      else if (pr.status === "reviewing") reviewing.push(pr);
      else if (pr.status === "waiting_on_author") waiting.push(pr);
    });

    setCount("c-queued", queued.length);
    setCount("c-reviewing", reviewing.length);
    setCount("c-waiting", waiting.length);
    setCount("c-done", d.done.length);
    setCount("c-dropped", d.dropped.length);
    $("dropped").hidden = d.dropped.length === 0;

    $("pick-next").disabled = queued.length === 0;

    // Scroll snap follows the card it was on, so a card added at the head
    // would land off-screen. Stay at the start if that is where the row was.
    var row = $("lane-queued"), atStart = row.scrollLeft <= 2;
    reconcile(row, queued, cardFor);
    if (atStart) row.scrollLeft = 0;
    reconcile($("lane-reviewing"), reviewing, cardFor);
    reconcile($("lane-waiting"), waiting, cardFor);
    reconcile($("lane-done"), d.done, closedRowFor);
    reconcile($("lane-dropped"), d.dropped, closedRowFor);

    state.firstRender = false;
  }

  function setCount(id, n) {
    var node = $(id);
    var t = n ? String(n) : "";
    if (node.textContent !== t) node.textContent = t;
  }

  function renderStats(s) {
    var parts = [
      [s.queued, "queued"],
      [s.reviewing + s.waiting_on_author, "in progress"],
      [s.done_this_week, "done this week"]
    ];
    if (s.median_wait_seconds != null) parts.push([dur(s.median_wait_seconds), "median wait", true]);
    var key = JSON.stringify(parts) + state.project;
    $("chart-link").setAttribute("href", analyticsHref());
    // Only the text is rebuilt; the icons after it keep their state and focus.
    var node = $("stats-text");
    if (node.dataset.key === key) return;
    node.dataset.key = key;
    node.textContent = "";
    parts.forEach(function (p, i) {
      if (i) node.appendChild(el("span", { class: "sep", "aria-hidden": "true", text: "·" }));
      if (p[2]) node.appendChild(el("span", null, [p[1] + " ", el("b", { text: String(p[0]) })]));
      else node.appendChild(el("span", null, [el("b", { text: String(p[0]) }), " " + p[1]]));
    });
  }

  // A newer prq release, from the "update" block of /api/summary. The server
  // only reports release pages on prq's GitHub; the prefix check is a second
  // guard, so the icon can never link anywhere else.
  var RELEASES = "https://github.com/thakreyn/prq/releases/";
  function renderUpdate(u) {
    var link = $("update-link");
    var show = !!(u && u.available && typeof u.url === "string" && u.url.indexOf(RELEASES) === 0);
    link.hidden = !show;
    if (!show) return;
    var label = "prq " + u.latest + " is available (you have " + u.current + "). Open the release notes";
    if (link.getAttribute("href") !== u.url) link.setAttribute("href", u.url);
    if (link.getAttribute("aria-label") !== label) {
      link.setAttribute("aria-label", label);
      link.setAttribute("title", "prq " + u.latest + " is available");
    }
  }

  function analyticsHref() {
    return "/analytics" + (state.project ? "#project=" + encodeURIComponent(state.project) : "");
  }

  function renderFilter(projects) {
    var current = state.project;
    var shown = projects.filter(function (p) {
      return p.open_count > 0 || p.name.toLowerCase() === current.toLowerCase();
    });
    var key = current + "|" + JSON.stringify(shown.map(function (p) { return [p.name, p.open_count]; }));
    var nav = $("filter");
    if (nav.dataset.key === key) return;
    nav.dataset.key = key;
    var hadFocus = nav.contains(document.activeElement) ? document.activeElement.dataset.name : null;
    nav.textContent = "";
    var items = [{ name: "", label: "All" }].concat(shown.map(function (p) {
      return { name: p.name, label: p.name, n: p.open_count };
    }));
    items.forEach(function (it) {
      var active = it.name.toLowerCase() === current.toLowerCase();
      var b = el("button", {
        type: "button",
        "aria-pressed": active ? "true" : "false",
        "data-name": it.name,
        onclick: function () { setProject(it.name); }
      }, [it.label, it.n ? el("span", { class: "n", text: String(it.n) }) : null]);
      nav.appendChild(b);
      if (hadFocus === it.name) b.focus();
    });
    // Hide the strip when there is nothing to choose between.
    nav.hidden = shown.length < 2 && !current;
  }

  // Keyed update: reuse unchanged nodes, animate out the ones that left.
  function reconcile(container, items, build) {
    var existing = {};
    Array.prototype.forEach.call(container.children, function (node) {
      if (!node.classList.contains("leaving")) existing[node.dataset.id] = node;
    });
    var animate = !state.firstRender && !reducedMotion();
    var prev = null;
    items.forEach(function (pr) {
      var sig = signature(pr);
      var node = existing[pr.id];
      var isNew = !node;
      if (node && node.dataset.sig !== sig) {
        var fresh = build(pr);
        fresh.dataset.sig = sig;
        container.replaceChild(fresh, node);
        node = fresh;
      } else if (!node) {
        node = build(pr);
        node.dataset.sig = sig;
      }
      delete existing[pr.id];
      var ref = prev ? prev.nextSibling : container.firstChild;
      if (node !== ref) container.insertBefore(node, ref);
      if (isNew && animate) {
        node.classList.add("entering");
        requestAnimationFrame(function () {
          requestAnimationFrame(function () { node.classList.remove("entering"); });
        });
      }
      prev = node;
    });
    Object.keys(existing).forEach(function (id) {
      var node = existing[id];
      if (!animate) { node.remove(); return; }
      node.classList.add("leaving");
      setTimeout(function () { node.remove(); }, 200);
    });
  }

  function reducedMotion() {
    return window.matchMedia && matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  function signature(pr) {
    return JSON.stringify([
      pr.updated_at, pr.status, pr.priority, pr.title, pr.repo, pr.number, pr.project,
      pr.requester, pr.tags, ageText(pr), state.project, !!state.pending[pr.id]
    ]);
  }

  // Time the card has sat in its current lane.
  function stateSince(pr) {
    if (pr.status === "queued") return pr.created_at;
    if (pr.status === "done" || pr.status === "dropped") return pr.closed_at;
    return (state.data && state.data.since[pr.id]) || pr.picked_at || pr.updated_at;
  }

  function ageText(pr) {
    return dur(secondsSince(stateSince(pr)));
  }

  function ageTitle(pr) {
    var a = "Added " + when(pr.created_at);
    if (pr.status === "reviewing") return "Reviewing for " + ageText(pr) + ". " + a;
    if (pr.status === "waiting_on_author") return "Waiting on the author for " + ageText(pr) + ". " + a;
    return a;
  }

  function cardFor(pr) {
    var busy = !!state.pending[pr.id];
    var actions;
    if (pr.status === "queued") {
      actions = [actionBtn(pr, "pick", "Pick", busy)];
    } else if (pr.status === "reviewing") {
      actions = [actionBtn(pr, "comment", "Commented", busy), actionBtn(pr, "done", "Done", busy)];
    } else {
      actions = [actionBtn(pr, "resume", "Resume", busy), actionBtn(pr, "done", "Done", busy)];
    }

    var meta = [];
    if (pr.project && !state.project) meta.push(el("span", { text: pr.project }));
    if (pr.requester) meta.push(el("span", { text: "@" + pr.requester }));
    (pr.tags || []).forEach(function (t) { meta.push(el("span", { class: "tag", text: t })); });

    var ref = refOf(pr);
    return el("article", { class: "card p" + pr.priority, "data-id": pr.id }, [
      el("div", { class: "card-top" }, [
        prioBtn(pr),
        el("span", { class: "age", title: ageTitle(pr), text: ageText(pr) }),
        moreBtn(pr)
      ]),
      el("a", { class: "title", href: pr.link, target: "_blank", rel: "noopener noreferrer", text: titleOf(pr) }),
      ref && pr.title ? el("div", { class: "ref", text: ref }) : null,
      el("div", { class: "meta" }, meta),
      el("div", { class: "actions" }, actions)
    ]);
  }

  // A row for a done PR (how long the review took) or a dropped one (how long
  // ago it was dropped).
  function closedRowFor(pr) {
    var dropped = pr.status === "dropped";
    var review = !dropped && pr.picked_at && pr.closed_at
      ? (Date.parse(pr.closed_at) - Date.parse(pr.picked_at)) / 1000 : null;
    var ref = refOf(pr);
    return el("div", { class: "done-row", "data-id": pr.id }, [
      el("div", null, [
        el("a", { class: "title", href: pr.link, target: "_blank", rel: "noopener noreferrer", text: titleOf(pr) }),
        ref && pr.title ? el("div", { class: "ref", text: ref }) : null
      ]),
      el("span", {
        class: "dur",
        title: dropped ? "Dropped " + when(pr.closed_at) : review != null ? "Review took " + durFine(review) + ". Done " + when(pr.closed_at) : "Done " + when(pr.closed_at),
        text: dropped ? ageText(pr) : review != null ? durFine(review) : "n/a"
      }),
      moreBtn(pr)
    ]);
  }

  function actionBtn(pr, action, label, busy) {
    return el("button", {
      class: "btn", type: "button", disabled: busy,
      onclick: function () { move(pr, [action]); }
    }, [label]);
  }

  function prioBtn(pr) {
    return el("button", {
      class: "prio p" + pr.priority, type: "button",
      "aria-haspopup": "menu", "aria-expanded": "false",
      "aria-label": "Priority P" + pr.priority + ". Change priority",
      onclick: function (e) { openMenu(e.currentTarget, "prio", pr); }
    }, ["P" + pr.priority]);
  }

  function moreBtn(pr) {
    return el("button", {
      class: "icon-btn", type: "button",
      "aria-haspopup": "menu", "aria-expanded": "false",
      "aria-label": "More actions",
      onclick: function (e) { openMenu(e.currentTarget, "more", pr); }
    }, ["⋯"]);
  }

  // ---------- menu ----------

  var PRIO_HINT = ["urgent", "high", "normal", "low"];

  function openMenu(anchor, kind, pr) {
    if (state.menu && state.menu.anchor === anchor) { closeMenu(); return; }
    closeMenu(true);
    var menu = $("menu");
    menu.textContent = "";
    var items = [];
    if (kind === "prio") {
      menu.setAttribute("aria-label", "Priority");
      for (var p = 0; p <= 3; p++) {
        (function (p) {
          items.push(el("button", {
            type: "button", role: "menuitemradio",
            "aria-checked": p === pr.priority ? "true" : "false",
            onclick: function () { closeMenu(); setPriority(pr, p); }
          }, [el("span", { class: "prio p" + p, text: "P" + p }), el("span", { class: "hint", text: PRIO_HINT[p] })]));
        })(p);
      }
    } else {
      menu.setAttribute("aria-label", "More actions");
      var item = function (label, actions) {
        items.push(el("button", { type: "button", role: "menuitem", onclick: function () { closeMenu(); move(pr, actions); } }, [label]));
      };
      if (pr.status === "done" || pr.status === "dropped") {
        item("Back to queue", ["reopen"]);
        item("Back to reviewing", ["reopen", "pick"]);
        item("Back to waiting on author", ["reopen", "pick", "comment"]);
      } else {
        if (pr.status !== "queued") item("Back to queue", ["requeue"]);
        item("Drop", ["drop"]);
      }
    }
    items.forEach(function (i) { menu.appendChild(i); });
    menu.hidden = false;
    anchor.setAttribute("aria-expanded", "true");
    state.menu = { anchor: anchor, kind: kind, id: pr.id };
    placeMenu(anchor, menu);
    var focusItem = menu.querySelector('[aria-checked="true"]') || menu.firstChild;
    focusItem.focus();
  }

  function placeMenu(anchor, menu) {
    var r = anchor.getBoundingClientRect();
    var mw = menu.offsetWidth, mh = menu.offsetHeight;
    var left = Math.min(r.left, window.innerWidth - mw - 8);
    var top = r.bottom + 4;
    if (top + mh > window.innerHeight - 8) top = Math.max(8, r.top - mh - 4);
    menu.style.left = Math.max(8, left) + "px";
    menu.style.top = top + "px";
  }

  function closeMenu(silent) {
    if (!state.menu) return;
    var anchor = state.menu.anchor;
    state.menu = null;
    $("menu").hidden = true;
    anchor.setAttribute("aria-expanded", "false");
    if (!silent && document.contains(anchor)) anchor.focus({ preventScroll: true });
    if (state.deferred) render();
  }

  document.addEventListener("mousedown", function (e) {
    if (!state.menu) return;
    if ($("menu").contains(e.target) || state.menu.anchor.contains(e.target)) return;
    closeMenu(true);
  });

  window.addEventListener("resize", function () { closeMenu(true); });
  document.addEventListener("scroll", function () { closeMenu(true); }, true);

  $("menu").addEventListener("keydown", function (e) {
    var items = Array.prototype.slice.call($("menu").querySelectorAll("button"));
    var i = items.indexOf(document.activeElement);
    if (e.key === "ArrowDown") { e.preventDefault(); items[(i + 1) % items.length].focus(); }
    else if (e.key === "ArrowUp") { e.preventDefault(); items[(i - 1 + items.length) % items.length].focus(); }
    else if (e.key === "Tab") { closeMenu(true); }
  });

  // ---------- writes ----------

  // Moves worth a toast: the card lands somewhere the user may not be looking.
  var PAST = { drop: "Dropped", requeue: "Back in the queue:", reopen: "Reopened" };

  // move runs state actions on a PR, in order. If one fails, the PR stays
  // where the ones before it put it, and the refresh shows that.
  function move(pr, actions) {
    if (state.pending[pr.id]) return;
    state.pending[pr.id] = true;
    render();
    actions.reduce(function (p, action) {
      return p.then(function () { return api("POST", "/api/prs/" + pr.id + "/" + action); });
    }, Promise.resolve())
      .then(function () {
        if (PAST[actions[0]]) toast(PAST[actions[0]] + " " + (refOf(pr) || titleOf(pr)) + ".");
      }, function (err) { toast(errorText(err)); })
      .then(function () { delete state.pending[pr.id]; return refresh(); });
  }

  function setPriority(pr, p) {
    if (p === pr.priority) return;
    api("PATCH", "/api/prs/" + pr.id, { priority: p })
      .catch(function (err) { toast(errorText(err)); })
      .then(refresh);
  }

  function pickNext() {
    var btn = $("pick-next");
    if (btn.disabled) return;
    btn.disabled = true;
    api("POST", "/api/prs/pick-next" + q({ project: state.project }))
      .then(function (pr) {
        toast("Picked " + (refOf(pr) || titleOf(pr)) + ".");
      }, function (err) {
        toast(err.status === 404 ? "Queue is empty." : errorText(err));
      })
      .then(refresh);
  }

  function errorText(err) {
    var msg = err.message ? err.message.charAt(0).toUpperCase() + err.message.slice(1) : "";
    if (err.status === 409) return msg + ". Showing the latest state.";
    if (err.status) return msg + ".";
    return "Can't reach prq. Check that the server is running.";
  }

  $("pick-next").addEventListener("click", pickNext);

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && state.menu) { e.preventDefault(); closeMenu(); return; }
    if (e.key === "Escape" && sync.open) { e.preventDefault(); closeSync($("sync").contains(document.activeElement)); return; }
    if (e.metaKey || e.ctrlKey || e.altKey || e.repeat) return;
    var t = e.target;
    if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
    if (state.menu) return;
    if (e.key === "p" || e.key === "P") { e.preventDefault(); pickNext(); }
    else if (e.key === "a" || e.key === "A") { e.preventDefault(); location.href = analyticsHref(); }
  });

  // ---------- GitHub sync: icon in the header, popover on hover or focus ----------
  //
  // The status comes from the "sync" block of /api/summary on the normal
  // refresh, so there is no extra polling. The server writes the message and
  // the fix; the page only lays them out.

  var COPY_ICON = '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" aria-hidden="true"><rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/><path d="M10.5 3.5v-.5A1.5 1.5 0 0 0 9 1.5H4A1.5 1.5 0 0 0 2.5 3v5A1.5 1.5 0 0 0 4 9.5h.5"/></svg>';
  var CHECK_ICON = '<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8.5l3.2 3L13 4.5"/></svg>';
  // Used only when the server sends no message.
  var SYNC_FALLBACK = {
    ok: "GitHub sync is on.",
    off: "GitHub sync is off.",
    warn: "GitHub sync needs attention.",
    error: "GitHub sync stopped."
  };
  var SYNC_STATE_WORD = { ok: "on", off: "off", warn: "needs attention", error: "error" };
  var SYNC_CLOSE_MS = 250;

  var sync = {
    status: null,     // last status from the server
    open: false,
    keyboard: false,  // opened by keyboard focus or a tap: stays until focus leaves, Escape or a click outside
    closeTimer: null,
    busy: false,      // a run or a toggle is in flight
    error: "",        // a failed toggle or run, shown in place of the message
    pointer: "",      // pointerType of the last pointerdown on the icon
    refocusing: false,
    epoch: 0          // bumped when a toggle or run starts and ends; older loads are stale
  };

  function syncAgo(iso) {
    var s = secondsSince(iso);
    if (s == null || isNaN(s)) return "";
    if (s < 5) return "just now";
    if (s < 60) return Math.floor(s) + "s ago";
    return dur(s) + " ago";
  }

  function renderSync(st) {
    if (!st) return; // an older server without sync
    sync.status = st;
    var root = $("sync");
    root.hidden = false;
    var stateName = SYNC_FALLBACK[st.state] ? st.state : "off";
    root.dataset.state = stateName;
    root.classList.toggle("busy", sync.busy);
    $("sync-btn").setAttribute("aria-label", "GitHub sync: " + SYNC_STATE_WORD[stateName]);

    var toggle = $("sync-toggle");
    toggle.setAttribute("aria-checked", st.enabled ? "true" : "false");
    toggle.querySelector(".switch-text").textContent = st.enabled ? "On" : "Off";
    // aria-disabled, not disabled: disabling the focused control would drop
    // focus to <body> and close a keyboard-opened popover.
    toggle.setAttribute("aria-disabled", sync.busy ? "true" : "false");

    var msg = $("sync-msg");
    msg.textContent = sync.error || st.message || SYNC_FALLBACK[stateName];
    msg.classList.toggle("err", !!sync.error);

    var meta = $("sync-meta");
    if (st.code === "ok" && st.last_run) {
      var parts = ["Synced " + syncAgo(st.last_run), (st.tracked || 0) + " tracked"];
      if (st.added) parts.push(st.added + " new");
      meta.textContent = parts.join(" · ");
      meta.hidden = false;
    } else {
      meta.hidden = true;
    }

    var fix = st.fix || {};
    var url = null;
    try { url = fix.url ? new URL(fix.url) : null; } catch (e) { /* not a URL */ }
    if (url && url.protocol !== "https:") url = null; // only ever link to https
    $("sync-fix").hidden = !fix.command && !url;
    $("sync-cmd-row").hidden = !fix.command;
    if ($("sync-cmd").textContent !== (fix.command || "")) $("sync-cmd").textContent = fix.command || "";
    var link = $("sync-link");
    link.hidden = !url;
    if (url && link.getAttribute("href") !== url.href) {
      link.setAttribute("href", url.href);
      link.textContent = /(^|\.)github\.com$/.test(url.hostname) ? "Open on GitHub" : "Open link";
    }

    var retry = $("sync-retry");
    retry.hidden = !st.enabled;
    retry.setAttribute("aria-disabled", sync.busy ? "true" : "false");
    retry.textContent = sync.busy ? "Syncing…" : st.code === "ok" ? "Sync now" : "Retry";
    if (sync.open) placeSyncPop();
  }

  function openSync(keyboard) {
    clearTimeout(sync.closeTimer);
    if (keyboard) sync.keyboard = true;
    if (sync.open) return;
    closeMenu(true);
    sync.open = true;
    if (sync.status) renderSync(sync.status); // refresh "Synced 40s ago"
    $("sync-pop").hidden = false;
    $("sync-btn").setAttribute("aria-expanded", "true");
    placeSyncPop();
  }

  function closeSync(refocus) {
    clearTimeout(sync.closeTimer);
    if (!sync.open) return;
    sync.open = false;
    sync.keyboard = false;
    if (sync.error && !sync.busy) { sync.error = ""; renderSync(sync.status); }
    $("sync-pop").hidden = true;
    $("sync-btn").setAttribute("aria-expanded", "false");
    if (refocus) {
      sync.refocusing = true; // focusin below must not reopen it
      $("sync-btn").focus({ preventScroll: true });
      sync.refocusing = false;
    }
  }

  function closeSyncSoon() {
    clearTimeout(sync.closeTimer);
    sync.closeTimer = setTimeout(function () {
      if (!sync.keyboard) closeSync(false);
    }, SYNC_CLOSE_MS);
  }

  // Keep the popover on screen when the header wraps on a narrow window.
  function placeSyncPop() {
    var pop = $("sync-pop");
    pop.style.transform = "";
    var r = pop.getBoundingClientRect();
    if (r.left < 8) pop.style.transform = "translateX(" + Math.ceil(8 - r.left) + "px)";
  }

  function syncErrText(err) {
    if (!err.status) return "Can't reach prq. Check that the server is running.";
    var m = err.message || "Something went wrong";
    return m.charAt(0).toUpperCase() + m.slice(1) + (/[.!?]$/.test(m) ? "" : ".");
  }

  function setSyncError(msg) {
    sync.error = msg;
    if (sync.status) renderSync(sync.status);
  }

  function runSync() {
    if (sync.busy) return;
    sync.busy = true;
    sync.epoch++;
    setSyncError("");
    api("POST", "/api/sync/run").then(function (st) {
      sync.busy = false;
      sync.epoch++;
      renderSync(st);
      return refresh(); // a run may have added PRs
    }, function (err) {
      sync.busy = false;
      sync.epoch++;
      setSyncError(syncErrText(err));
    });
  }

  function setSyncEnabled(on) {
    if (sync.busy || !sync.status) return;
    sync.busy = true;
    sync.epoch++;
    sync.error = "";
    // Show the new position at once; the server's status follows.
    renderSync(Object.assign({}, sync.status, { enabled: on }));
    api("PUT", "/api/config", { sync: on }).then(function () {
      return api("GET", "/api/sync");
    }).then(function (st) {
      sync.busy = false;
      sync.epoch++;
      renderSync(st);
      return refresh();
    }, function (err) {
      sync.busy = false;
      sync.epoch++;
      sync.error = syncErrText(err);
      renderSync(Object.assign({}, sync.status, { enabled: !on }));
    });
  }

  function copySyncCommand() {
    var text = $("sync-cmd").textContent;
    var btn = $("sync-copy");
    var copied = function () {
      btn.innerHTML = CHECK_ICON;
      btn.setAttribute("aria-label", "Copied");
      setTimeout(function () {
        btn.innerHTML = COPY_ICON;
        btn.setAttribute("aria-label", "Copy command");
      }, 1500);
    };
    var fallback = function () {
      var range = document.createRange();
      range.selectNodeContents($("sync-cmd"));
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (e) { /* handled below */ }
      if (ok) copied();
      else setSyncError("Couldn't copy. The command is selected: copy it with " + (/Mac/.test(navigator.platform) ? "⌘C" : "Ctrl+C") + ".");
    };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(copied, fallback);
    } else {
      fallback();
    }
  }

  (function wireSync() {
    var root = $("sync"), btn = $("sync-btn");
    $("sync-copy").innerHTML = COPY_ICON;

    root.addEventListener("mouseenter", function () { openSync(false); });
    root.addEventListener("mouseleave", function () { if (!sync.keyboard) closeSyncSoon(); });

    btn.addEventListener("pointerdown", function (e) { sync.pointer = e.pointerType; });
    // A mouse opens it by hovering; a tap or Enter pins it open or closes it.
    btn.addEventListener("click", function () {
      var mouse = sync.pointer === "mouse";
      sync.pointer = "";
      if (mouse) { openSync(false); return; }
      if (sync.open && sync.keyboard) closeSync(false);
      else openSync(true);
    });
    root.addEventListener("focusin", function (e) {
      if (!sync.refocusing && e.target.matches(":focus-visible")) openSync(true);
    });
    root.addEventListener("focusout", function (e) {
      if (!root.contains(e.relatedTarget) && sync.keyboard) closeSync(false);
    });
    document.addEventListener("mousedown", function (e) {
      if (sync.open && !root.contains(e.target)) closeSync(false);
    });
    window.addEventListener("resize", function () { if (sync.open) placeSyncPop(); });

    $("sync-toggle").addEventListener("click", function () {
      setSyncEnabled(this.getAttribute("aria-checked") !== "true");
    });
    $("sync-retry").addEventListener("click", runSync);
    $("sync-copy").addEventListener("click", copySyncCommand);
  })();

  // ---------- toast and connection ----------

  var toastTimer = null;
  var offline = false;

  function toast(msg, sticky) {
    var t = $("toast");
    t.textContent = msg;
    t.hidden = false;
    clearTimeout(toastTimer);
    if (!sticky) toastTimer = setTimeout(function () { t.hidden = true; }, 4500);
  }

  function showOffline(err) {
    offline = true;
    toast(err && err.status ? err.message : "Can't reach prq. Retrying every 10 seconds.", true);
  }

  function clearOffline() {
    if (!offline) return;
    offline = false;
    $("toast").hidden = true;
  }

  // ---------- polling ----------

  var timer = null;
  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(function () {
      if (document.hidden) return; // resumes on visibilitychange
      refresh().then(schedule);
    }, POLL_MS);
  }

  document.addEventListener("visibilitychange", function () {
    if (!document.hidden) refresh().then(schedule);
  });

  state.project = readProject();
  showGreeting();
  $("greeting").addEventListener("dblclick", function () { editName(); });
  $("greeting").addEventListener("keydown", function (e) {
    if (e.target === this && e.key === "Enter") { e.preventDefault(); editName(); }
  });
  loadName();
  refresh().then(schedule);
})();
