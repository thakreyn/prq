// prq analytics page. Reads GET /api/analytics (docs/API.md) and draws it.
(function () {
  "use strict";

  var STORE_KEY = "prq.project";       // shared with the queue page
  var RANGE_KEY = "prq.analytics.range";
  var RANGES = [["7d", "7 days"], ["30d", "30 days"], ["90d", "90 days"]];
  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  var WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
  var SHOWN = 8;

  var state = {
    range: "30d",
    project: "",     // "" means all projects
    data: null,
    error: null,
    seq: 0,          // guards against out-of-order responses
    open: null,      // id of the PR whose timeline is expanded
    all: false       // show every reviewed PR, not just the first few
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
        else if (k === "style") node.style.cssText = v;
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

  // Duration in seconds: 40m, 2.5h, 30h, 3.2d. "–" when unknown.
  // An http(s) URL for a stored PR link: links saved without a scheme get
  // https://, and any other scheme (javascript:, data:) gets no link.
  function safeHref(link) {
    if (!link) return null;
    if (/^https?:\/\//i.test(link)) return link;
    if (/^[a-z][a-z0-9+.-]*:/i.test(link)) return null;
    return "https://" + link.replace(/^\/+/, "");
  }

  function fmt(sec) {
    if (sec == null || isNaN(sec)) return "–";
    var m = Math.round(sec / 60);
    if (m < 60) return m + "m";
    var h = sec / 3600;
    if (h < 9.95) return h.toFixed(1) + "h";
    if (h < 47.5) return Math.round(h) + "h";
    return (h / 24).toFixed(1) + "d";
  }

  function dayLabel(d) { return d.getDate() + " " + MONTHS[d.getMonth()]; }

  function fullTime(d) {
    return d.toLocaleString(undefined, { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  }

  function date(iso) { return iso ? new Date(iso) : null; }

  function plural(n, one, many) { return n === 1 ? one : many; }

  function api(path) {
    return fetch(path, { headers: { "Accept": "application/json" } }).then(function (res) {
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

  // ---------- range and project (URL hash first, then localStorage) ----------

  function hashParam(name) {
    var m = new RegExp("(?:^|[#&])" + name + "=([^&]*)").exec(location.hash);
    if (!m) return null;
    try { return decodeURIComponent(m[1]); } catch (e) { return null; } // malformed %-escape
  }

  function stored(key) {
    try { return localStorage.getItem(key) || ""; } catch (e) { return ""; }
  }

  function store(key, value) {
    try {
      if (value) localStorage.setItem(key, value);
      else localStorage.removeItem(key);
    } catch (e) { /* storage blocked */ }
  }

  function validRange(r) {
    return RANGES.some(function (x) { return x[0] === r; }) ? r : null;
  }

  function readHash() {
    var p = hashParam("project");
    return {
      range: validRange(hashParam("range")) || validRange(stored(RANGE_KEY)) || "30d",
      project: p != null ? p : stored(STORE_KEY)
    };
  }

  function writeHash() {
    var hash = "#range=" + state.range + (state.project ? "&project=" + encodeURIComponent(state.project) : "");
    if (location.hash !== hash) history.replaceState(null, "", location.pathname + location.search + hash);
    $("back").href = "/" + (state.project ? "#project=" + encodeURIComponent(state.project) : "");
  }

  function setView(range, project) {
    if (range === state.range && project === state.project) return;
    state.range = range;
    state.project = project;
    state.open = null;
    state.all = false;
    store(RANGE_KEY, range);
    store(STORE_KEY, project);
    writeHash();
    renderControls();
    load();
  }

  window.addEventListener("hashchange", function () {
    var h = readHash();
    setView(h.range, h.project);
  });

  // ---------- loading ----------

  function load() {
    var seq = ++state.seq;
    var body = $("body");
    body.classList.add("loading");
    body.setAttribute("aria-busy", "true");
    return api("/api/analytics" + q({ range: state.range, project: state.project })).then(function (data) {
      if (seq !== state.seq) return;
      state.data = data;
      state.error = null;
      render();
    }, function (err) {
      if (seq !== state.seq) return;
      state.error = err.status ? err.message : "Can't reach prq. Check that the server is running.";
      render();
    });
  }

  // ---------- rendering ----------

  function render() {
    var body = $("body");
    body.classList.remove("loading");
    body.setAttribute("aria-busy", "false");
    renderControls();
    body.textContent = "";
    if (state.error) {
      body.appendChild(el("p", { class: "an-msg", role: "alert", text: state.error }));
      return;
    }
    var d = state.data;
    if (!d) return;
    body.appendChild(statsTiles(d));
    body.appendChild(el("div", { class: "an-charts" }, [barChart(d), splitCard(d)]));
    body.appendChild(el("div", { class: "an-breakdowns" }, [byPriority(d), byProject(d), byRequester(d)]));
    body.appendChild(prList(d));
    var path = "/api/analytics" + q({ range: state.range, project: state.project });
    body.appendChild(el("p", { class: "an-foot" }, [
      "Same numbers for agents: ",
      el("a", { href: path, text: "GET " + path })
    ]));
  }

  function renderControls() {
    var ranges = $("ranges");
    ranges.textContent = "";
    RANGES.forEach(function (r, i) {
      ranges.appendChild(el("button", {
        type: "button",
        "aria-pressed": r[0] === state.range ? "true" : "false",
        title: "Last " + r[1] + " (" + (i + 1) + ")",
        onclick: function () { setView(r[0], state.project); }
      }, [r[1]]));
    });

    var d = state.data;
    var rt = $("range-text");
    if (d && d.from && d.to) {
      var from = date(d.from), to = date(d.to);
      rt.textContent = dayLabel(from) + (from.getFullYear() !== to.getFullYear() ? " " + from.getFullYear() : "") +
        " – " + dayLabel(to) + " " + to.getFullYear();
    }

    renderTabs(d ? d.projects || [] : [], d ? d.reviewed_all : 0);
  }

  function renderTabs(projects, all) {
    var current = state.project;
    var named = projects.filter(function (p) { return p.project; });
    var items = [{ name: "", label: "All", n: all || 0 }].concat(named.map(function (p) {
      return { name: p.project, label: p.project, n: p.reviewed };
    }));
    if (current && !named.some(function (p) { return p.project.toLowerCase() === current.toLowerCase(); })) {
      items.push({ name: current, label: current, n: 0 });
    }
    var nav = $("tabs");
    var hadFocus = nav.contains(document.activeElement) ? document.activeElement.getAttribute("data-name") : null;
    nav.textContent = "";
    items.forEach(function (it) {
      var active = it.name.toLowerCase() === current.toLowerCase();
      var b = el("button", {
        type: "button",
        "aria-pressed": active ? "true" : "false",
        "data-name": it.name,
        onclick: function () { setView(state.range, it.name); }
      }, [it.label, el("span", { class: "n", text: String(it.n || 0) })]);
      nav.appendChild(b);
      if (hadFocus === it.name) b.focus();
    });
    nav.hidden = items.length < 2;
  }

  function statsTiles(d) {
    var days = d.days;
    var delta = d.reviewed - d.reviewed_prev;
    var deltaText = (delta === 0 ? "same as" : (delta > 0 ? "+" + delta : String(delta)) + " vs") + " the " + days + " days before";
    var tiles = [
      ["Reviewed", String(d.reviewed), deltaText],
      ["Median wait", fmt(d.median_wait_seconds),
        d.median_wait_prev_seconds == null ? "added to picked" : "was " + fmt(d.median_wait_prev_seconds)],
      ["Median review time", fmt(d.median_review_seconds), "hands-on, all rounds"],
      ["Median turnaround", fmt(d.median_turnaround_seconds), "added to done"],
      ["Dropped", String(d.dropped), plural(d.dropped, "PR closed without review", "PRs closed without review")]
    ];
    return el("div", { class: "an-stats" }, tiles.map(function (t) {
      return el("div", { class: "an-stat" }, [
        el("span", { class: "k", text: t[0] }),
        el("span", { class: "v", text: t[1] }),
        el("span", { class: "s", text: t[2] })
      ]);
    }));
  }

  function barChart(d) {
    var buckets = d.buckets || [];
    var weekly = d.bucket === "week";
    var n = buckets.length;
    var max = Math.max.apply(null, [1].concat(buckets.map(function (b) { return b.count; })));
    var perWeek = d.days ? (d.reviewed / (d.days / 7)).toFixed(1) : "0";
    var idle = d.reviewed + " in " + d.days + " days · " + perWeek + " a week";
    var readout = el("span", { class: "mono", text: idle });

    var busiest = null;
    var tips = buckets.map(function (b) {
      var start = date(b.start);
      var when = weekly ? "Week of " + dayLabel(start) : (d.days === 7 ? WEEKDAYS[start.getDay()] + " " : "") + dayLabel(start);
      if (!busiest || b.count > busiest.count) busiest = { count: b.count, when: when };
      return when + " · " + b.count + " reviewed";
    });

    var dense = n > 14;
    var chart = el("div", {
      class: "an-bars" + (dense ? " dense" : ""),
      role: "img",
      "aria-label": "PRs reviewed per " + (weekly ? "week" : "day") + ": " + d.reviewed + " in " + d.days + " days" +
        (busiest && busiest.count ? ", most on " + busiest.when.replace(/^Week of /, "the week of ") + " (" + busiest.count + ")" : "") + "."
    });
    var labels = el("div", { class: "an-bar-labels mono" + (dense ? " dense" : ""), "aria-hidden": "true" });

    function hover(i) {
      Array.prototype.forEach.call(chart.children, function (b, j) { b.classList.toggle("on", j === i); });
      chart.classList.toggle("hovering", i >= 0);
      readout.textContent = i >= 0 ? tips[i] : idle;
    }

    buckets.forEach(function (b, i) {
      var start = date(b.start);
      var h = b.count === 0 ? 2 : Math.max(4, Math.round((b.count / max) * 132));
      chart.appendChild(el("div", {
        class: "an-bar" + (b.count === 0 ? " zero" : ""),
        title: tips[i],
        onpointerenter: function () { hover(i); },
        onpointerdown: function () { hover(i); }
      }, [el("i", { style: "height:" + h + "px" })]));
      var back = n - 1 - i;
      var label = weekly ? (back % 2 === 0 ? dayLabel(start) : "")
        : d.days === 7 ? WEEKDAYS[start.getDay()]
        : (back % 7 === 0 ? dayLabel(start) : "");
      labels.appendChild(el("span", { text: label }));
    });
    chart.addEventListener("pointerleave", function () { hover(-1); });

    return el("section", { class: "an-card wide", "aria-labelledby": "h-bars" }, [
      el("div", { class: "an-card-head" }, [el("h2", { id: "h-bars", text: "PRs reviewed" }), readout]),
      chart,
      labels
    ]);
  }

  // The time of one real PR, the one with the median turnaround, so the
  // phases add up to its turnaround.
  function splitCard(d) {
    var m = d.median_pr;
    var parts = [
      ["Queued, before you picked it", m ? m.wait_seconds : 0, "var(--s3)", m ? m.wait_seconds : null],
      ["Reviewing", m ? m.review_seconds : 0, "var(--s1)", m ? m.review_seconds : null],
      ["Waiting on author", m ? m.author_seconds : 0, "var(--s2)", m ? m.author_seconds : null]
    ];
    var sum = parts.reduce(function (a, p) { return a + p[1]; }, 0);
    var share = function (v) { return sum ? Math.round((v / sum) * 100) : 0; };

    var bar = el("div", { class: "an-split", role: "img", "aria-label": parts.map(function (p) {
      return p[0] + " " + fmt(p[3]) + (sum ? " (" + share(p[1]) + "%)" : "");
    }).join(", ") });
    if (sum) {
      parts.forEach(function (p) {
        if (!p[1]) return;
        bar.appendChild(el("i", { title: p[0] + " " + fmt(p[1]), style: "width:" + Math.max(2, (p[1] / sum) * 100).toFixed(1) + "%;background:" + p[2] }));
      });
    } else {
      bar.appendChild(el("i", { class: "empty" }));
    }

    var legend = el("div", { class: "an-legend" }, parts.map(function (p) {
      return el("div", null, [
        el("span", { class: "sw", "aria-hidden": "true", style: "background:" + p[2] }),
        el("span", { class: "l", text: p[0] }),
        el("span", { class: "p", text: sum ? share(p[1]) + "%" : "–" }),
        el("span", { class: "d", text: fmt(p[3]) })
      ]);
    }));

    var note = d.reviewed
      ? "The median PR spent " + share(parts[0][1]) + "% of its life in your queue and " + share(parts[1][1]) + "% being reviewed."
      : "No reviews in this range.";

    return el("section", { class: "an-card narrow", "aria-labelledby": "h-split" }, [
      el("div", { class: "an-card-head" }, [el("h2", { id: "h-split", text: "Where the time goes" }), el("span", { class: "mono", title: m ? m.title : null, text: "median PR" })]),
      bar,
      legend,
      el("p", { class: "an-note", text: note })
    ]);
  }

  // A small table: cols = [[header, width or null, numeric?]], rows = arrays of cells.
  function table(title, id, cols, rows, emptyText) {
    var head = el("tr", null, cols.map(function (c) {
      return el("th", { scope: "col", class: c[2] ? "num" : null, style: c[1] ? "width:" + c[1] + "px" : null, text: c[0] });
    }));
    var body = el("tbody", null, rows.length ? rows : [
      el("tr", { class: "empty" }, [el("td", { colspan: String(cols.length), text: emptyText })])
    ]);
    return el("section", { "aria-labelledby": id }, [
      el("h2", { id: id, text: title }),
      el("table", { class: "an-table" }, [el("thead", null, [head]), body])
    ]);
  }

  function td(text, cls, extra) {
    var a = { class: cls || null, text: text };
    for (var k in extra || {}) a[k] = extra[k];
    return el("td", a);
  }

  function byPriority(d) {
    var rows = (d.by_priority || []).map(function (r) {
      return el("tr", null, [
        el("td", null, [el("span", { class: "pc p" + r.priority, text: "P" + r.priority })]),
        td(String(r.count), "num"),
        td(fmt(r.median_wait_seconds), "num"),
        td(fmt(r.median_turnaround_seconds), "num dim")
      ]);
    });
    return table("By priority", "h-prio",
      [["Priority"], ["PRs", 56, true], ["Wait", 80, true], ["Total", 80, true]], rows, "No reviews.");
  }

  function byProject(d) {
    var list = d.by_project || [];
    var max = Math.max.apply(null, [1].concat(list.map(function (r) { return r.count; })));
    var rows = list.map(function (r) {
      return el("tr", null, [
        td(r.project || "No project", r.project ? null : "dim", { title: r.project || null }),
        el("td", { class: "share" }, [el("span", { class: "an-share", style: "width:" + Math.round((r.count / max) * 100) + "%" })]),
        td(String(r.count), "num"),
        td(fmt(r.median_turnaround_seconds), "num dim")
      ]);
    });
    return table("By project", "h-proj",
      [["Project"], ["Share", 120], ["PRs", 40, true], ["Total", 72, true]], rows, "No reviews.");
  }

  function byRequester(d) {
    var rows = (d.by_requester || []).slice(0, 5).map(function (r) {
      var who = r.requester ? (r.requester.charAt(0) === "@" ? r.requester : "@" + r.requester) : "Unknown";
      return el("tr", null, [
        td(who, r.requester ? null : "dim", { title: who }),
        td(String(r.count), "num"),
        td(r.avg_rounds == null ? "–" : Number(r.avg_rounds).toFixed(1) + " avg", "num dim")
      ]);
    });
    return table("Who asked", "h-req",
      [["Requester"], ["PRs", 40, true], ["Rounds", 80, true]], rows, "No reviews.");
  }

  // ---------- reviewed PRs ----------

  var COLS = ["Closed", "PR", "Project", "Prio", "Waited", "Review", "Author", "Rounds", "Total"];

  function prList(d) {
    var prs = d.prs || [];
    var shown = state.all ? prs : prs.slice(0, SHOWN);
    var rows = el("div", { class: "an-rows" }, [
      el("div", { class: "an-grid th", "aria-hidden": "true" }, COLS.map(function (c, i) {
        return el("span", { class: i >= 4 ? "r" : null, text: c });
      }))
    ]);
    shown.forEach(function (pr) { rows.appendChild(prItem(pr)); });
    if (!prs.length) rows.appendChild(el("p", { class: "an-empty", text: "Nothing closed in this range." }));

    var section = el("section", { class: "an-list", id: "prs", "aria-labelledby": "h-prs" }, [
      el("div", { class: "an-list-head" }, [
        el("h2", { id: "h-prs" }, ["Reviewed PRs", el("span", { class: "count", text: String(prs.length) })]),
        prs.length ? el("span", { class: "hint", text: "Click a row for its timeline" }) : null
      ]),
      el("div", { class: "an-scroll" }, [rows]),
      prs.length > SHOWN ? el("button", {
        class: "an-more", type: "button",
        onclick: function () { state.all = !state.all; rerenderList("more"); }
      }, [state.all ? "Show fewer" : "Show all " + prs.length]) : null
    ]);
    return section;
  }

  function rerenderList(focus) {
    var old = $("prs");
    if (!old || !state.data) return;
    var fresh = prList(state.data);
    old.parentNode.replaceChild(fresh, old);
    var target = focus === "more" ? fresh.querySelector(".an-more")
      : fresh.querySelector('.an-row[data-id="' + focus + '"]');
    if (target) target.focus({ preventScroll: true });
  }

  function prItem(pr) {
    var open = state.open === pr.id;
    var dropped = pr.status === "dropped";
    var ref = (pr.repo || "") + (pr.number != null ? " #" + pr.number : "");
    var closed = date(pr.closed_at);
    var tlId = "tl-" + pr.id;
    var row = el("button", {
      class: "an-row", type: "button",
      "data-id": String(pr.id),
      "aria-expanded": open ? "true" : "false",
      "aria-controls": open ? tlId : null,
      onclick: function () {
        state.open = state.open === pr.id ? null : pr.id;
        rerenderList(pr.id);
      }
    }, [el("span", { class: "an-grid" }, [
      el("span", { class: "mono dim", title: closed ? fullTime(closed) : null, text: closed ? dayLabel(closed) : "–" }),
      el("span", { class: "pr" }, [
        el("span", { class: "t", title: pr.title || ref, text: (pr.title || ref || pr.link) + (dropped ? " (dropped)" : "") }),
        el("span", { class: "ref mono", text: ref })
      ]),
      el("span", { class: "proj dim", text: pr.project || "–" }),
      el("span", { class: "pc p" + pr.priority, text: "P" + pr.priority }),
      el("span", { class: "mono r", text: fmt(pr.wait_seconds) }),
      el("span", { class: "mono r", text: pr.review_seconds ? fmt(pr.review_seconds) : "–" }),
      el("span", { class: "mono r", text: pr.author_seconds ? fmt(pr.author_seconds) : "–" }),
      el("span", { class: "mono r dim", text: String(pr.rounds || 0) }),
      el("span", { class: "mono r b", text: fmt(pr.turnaround_seconds) })
    ])]);
    return el("div", { class: "an-item" + (dropped ? " dropped" : "") }, [row, open ? timeline(pr, tlId) : null]);
  }

  // Segment bar and step list from the PR's event timeline.
  var PHASE = { added: "queued", reopened: "queued", requeued: "queued", picked: "review", resumed: "review", commented: "author" };
  var PHASE_STYLE = {
    queued: ["var(--s3)", "Queued"],
    review: ["var(--s1)", "Review round"],
    author: ["var(--s2)", "Waiting on author"]
  };

  function timeline(pr, id) {
    var evs = (pr.timeline || []).filter(function (e) { return e.at; });
    var start = evs.length ? Date.parse(evs[0].at) : null;
    var end = evs.length ? Date.parse(evs[evs.length - 1].at) : null;
    var total = start != null ? Math.max(1, end - start) : 1;

    var bar = el("div", { class: "an-tl-bar", "aria-hidden": "true" });
    var steps = el("ol", { class: "an-tl-steps" });
    var round = 0;

    evs.forEach(function (e, i) {
      var at = Date.parse(e.at);
      var next = evs[i + 1] ? Date.parse(evs[i + 1].at) : null;
      var phase = PHASE[e.type];
      if (phase && next != null) {
        // Put back without a comment: shown, but not a round.
        var undone = phase === "review" && evs[i + 1].type === "requeued";
        if (phase === "review" && !undone) round++;
        var style = PHASE_STYLE[phase];
        var span = (next - at) / 1000;
        bar.appendChild(el("i", {
          title: style[1] + (phase === "review" && !undone ? " " + round : "") + " " + fmt(span),
          style: "width:" + Math.max(0.6, ((next - at) / total) * 100).toFixed(2) + "%;background:" + style[0]
        }));
      }
      var what = null;
      if (e.type === "added") what = "added";
      else if (e.type === "reopened") what = "reopened";
      else if (e.type === "requeued") what = "back to the queue";
      else if (e.type === "picked") what = "picked after " + fmt((at - start) / 1000);
      else if (e.type === "commented") what = next != null ? "commented, author had it " + fmt((next - at) / 1000) : "commented";
      else if (e.type === "done") what = "done, " + fmt((at - start) / 1000) + " end to end";
      else if (e.type === "dropped") what = "dropped after " + fmt((at - start) / 1000);
      if (!what) return; // resumed: covered by "author had it"
      var d = new Date(at);
      steps.appendChild(el("li", null, [el("time", { datetime: e.at, title: fullTime(d), text: dayLabel(d) }), what]));
    });
    var href = safeHref(pr.link);
    if (href) steps.appendChild(el("li", null, [el("a", { href: href, target: "_blank", rel: "noopener noreferrer", text: "open PR ↗" })]));

    return el("div", { class: "an-tl", id: id }, [evs.length > 1 ? bar : null, steps]);
  }

  // ---------- keyboard ----------

  document.addEventListener("keydown", function (e) {
    if (e.metaKey || e.ctrlKey || e.altKey || e.repeat) return;
    var t = e.target;
    if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
    if (e.key === "q" || e.key === "Q") { e.preventDefault(); location.href = $("back").href; return; }
    var i = ["1", "2", "3"].indexOf(e.key);
    if (i >= 0) { e.preventDefault(); setView(RANGES[i][0], state.project); }
  });

  // Fresh numbers when coming back to the tab.
  document.addEventListener("visibilitychange", function () {
    if (!document.hidden) load();
  });

  var initial = readHash();
  state.range = initial.range;
  state.project = initial.project;
  writeHash();
  renderControls();
  load();
})();
