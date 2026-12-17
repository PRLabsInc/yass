import html
import json
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
SITE = os.path.join(ROOT, "site")
DATA = os.path.join(os.path.dirname(os.path.abspath(__file__)), "data.json")
BASE = "https://yass.prlabs.si"

ROWS = [
    ("runs_where", "Where sandboxes run"),
    ("isolation", "Isolation"),
    ("pricing", "Pricing"),
    ("open_source", "Open source"),
    ("persistence", "Snapshots and persistence"),
    ("gpu", "GPUs"),
    ("browser", "Browser and desktop"),
    ("mcp", "MCP server for agents"),
]


def e(s):
    return html.escape(s or "", quote=True)


def styles():
    src = open(os.path.join(SITE, "index.html"), encoding="utf-8").read()
    return re.search(r"<style>(.*?)</style>", src, re.S).group(1)


EXTRA = """
    .crumbs { font-size: 0.85rem; color: var(--text-3); margin-bottom: 1.4rem; }
    .crumbs a { color: var(--text-2); text-decoration: none; }
    .crumbs a:hover { color: var(--text); }
    .cmp-hero { padding: clamp(2.5rem, 6vw, 4.5rem) 0 clamp(2.5rem, 5vw, 3.75rem); }
    @media (min-width: 981px) and (min-height: 600px) { .hero.cmp-hero { min-height: 0; display: block; } }
    .cmp-hero h1 { max-width: 18ch; }
    .vs-logos { display: flex; align-items: center; gap: 1rem; margin-bottom: 1.6rem; }
    .vs-logos .lg { width: 56px; height: 56px; border-radius: 14px; background: #fff; display: grid; place-items: center; overflow: hidden; border: 1px solid var(--line-strong); }
    .vs-logos .lg img { width: 34px; height: 34px; object-fit: contain; display: block; }
    .vs-logos .lg.ys { background: #fff; }
    .vs-logos .lg.ys img { width: 40px; }
    .vs-logos b { font-family: var(--mono); font-weight: 400; font-size: 0.9rem; color: var(--text-3); }
    .answer { margin-top: 1.5rem; max-width: 44rem; font-size: 1.08rem; line-height: 1.65; color: var(--text-2); }
    .checked { margin-top: 1.3rem; font-family: var(--mono); font-size: 0.76rem; color: var(--text-3); }
    .tbl-wrap { border: 1px solid var(--line); border-radius: 16px; overflow: hidden; }
    table.cmp { width: 100%; border-collapse: collapse; font-size: 0.95rem; }
    table.cmp th, table.cmp td { text-align: left; vertical-align: top; padding: 1rem 1.2rem; border-bottom: 1px solid var(--line); }
    table.cmp tr:last-child th, table.cmp tr:last-child td { border-bottom: 0; }
    table.cmp thead th { background: var(--surface); font-weight: 600; font-size: 0.9rem; }
    table.cmp thead th .hd { display: inline-flex; align-items: center; gap: 0.5rem; }
    table.cmp thead th img { width: 18px; height: 18px; object-fit: contain; }
    table.cmp tbody th { width: 22%; font-weight: 500; color: var(--text-2); font-size: 0.9rem; }
    table.cmp td { width: 39%; color: var(--text); }
    table.cmp td.ours { background: #fffaf6; }
    table.cmp td .np { color: var(--text-3); }
    table.cmp sup a { font-family: var(--mono); font-size: 0.7rem; color: var(--text-3); text-decoration: none; margin-left: 0.2rem; }
    table.cmp sup a:hover { color: var(--accent); }
    @media (max-width: 700px) {
      table.cmp thead { display: none; }
      table.cmp tbody tr { display: block; padding: 0.9rem 1rem; border-bottom: 1px solid var(--line); }
      table.cmp tbody tr:last-child { border-bottom: 0; }
      table.cmp tbody th, table.cmp tbody td { display: block; width: auto; padding: 0.2rem 0; border: 0; }
      table.cmp tbody th { font-size: 0.8rem; color: var(--text-3); margin-bottom: 0.25rem; }
      table.cmp td::before { content: attr(data-l); display: block; font-family: var(--mono); font-size: 0.72rem; color: var(--text-3); }
      table.cmp td.ours { background: transparent; }
      table.cmp td + td { margin-top: 0.5rem; }
    }
    .sources { margin-top: 1.2rem; font-size: 0.82rem; color: var(--text-3); }
    .sources ol { margin: 0.5rem 0 0; padding-left: 1.2rem; display: grid; gap: 0.2rem; }
    .sources a { color: var(--text-2); overflow-wrap: anywhere; }
    .chips { display: flex; flex-wrap: wrap; gap: 0.4rem; margin-bottom: 1.6rem; }
    .chips button { font-family: var(--mono); font-size: 0.8rem; padding: 0.42rem 0.8rem; border-radius: 999px; border: 1px solid var(--line-strong); background: #fff; color: var(--text-2); cursor: pointer; }
    .chips button[aria-pressed="true"] { border-color: var(--accent); color: var(--accent); background: var(--accent-soft); }
    .cards { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 1rem; }
    @media (max-width: 1000px) { .cards { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
    @media (max-width: 640px) { .cards { grid-template-columns: 1fr; } }
    .card { display: flex; flex-direction: column; border: 1px solid var(--line); border-radius: 16px; padding: 1.25rem 1.3rem 1.2rem; text-decoration: none; color: inherit; background: #fff; transition: border-color 0.18s, transform 0.18s, box-shadow 0.18s; }
    .card:hover { border-color: var(--accent); transform: translateY(-2px); box-shadow: 0 18px 40px -28px rgba(27,26,23,0.35); }
    .card[hidden] { display: none; }
    .card .top { display: flex; align-items: center; gap: 0.7rem; }
    .card .top img { width: 28px; height: 28px; object-fit: contain; border-radius: 6px; }
    .card .top h3 { font-size: 1.05rem; }
    .card .tag { margin-left: auto; font-family: var(--mono); font-size: 0.7rem; color: var(--text-3); border: 1px solid var(--line); border-radius: 999px; padding: 0.15rem 0.55rem; white-space: nowrap; }
    .card p { margin-top: 0.7rem; font-size: 0.92rem; color: var(--text-2); flex: 1; }
    .card dl { margin: 0.9rem 0 0; display: grid; grid-template-columns: auto 1fr; gap: 0.3rem 0.8rem; font-size: 0.84rem; }
    .card dt { color: var(--text-3); }
    .card dd { margin: 0; color: var(--text); }
    .card .go { margin-top: 1rem; font-size: 0.86rem; font-weight: 600; color: var(--accent); }
    .more { display: flex; flex-wrap: wrap; gap: 0.5rem; }
    .more a { display: inline-flex; align-items: center; gap: 0.45rem; border: 1px solid var(--line); border-radius: 999px; padding: 0.4rem 0.8rem; font-size: 0.88rem; text-decoration: none; color: var(--text-2); }
    .more a:hover { border-color: var(--accent); color: var(--text); }
    .more img { width: 16px; height: 16px; object-fit: contain; }
"""


def fact(v):
    if isinstance(v, dict):
        return v.get("v") or "", v.get("src") or ""
    return v or "", ""


GTM = """  <script>(function(w,d){var c=null;try{c=localStorage.getItem('yass-consent')}catch(e){}w.yassTags=function(){if(w.yassTagsOn)return;w.yassTagsOn=true;(function(w,d,s,l,i){w[l]=w[l]||[];w[l].push({'gtm.start':new Date().getTime(),event:'gtm.js'});var f=d.getElementsByTagName(s)[0],j=d.createElement(s),dl=l!='dataLayer'?'&l='+l:'';j.async=true;j.src='https://www.googletagmanager.com/gtm.js?id='+i+dl;f.parentNode.insertBefore(j,f);})(w,d,'script','dataLayer','GTM-PJW4D47G')};if(c==='yes')w.yassTags()})(window,document);</script>
"""

CONSENT = """<div class="consent" id="consent" role="region" aria-label="Cookie consent" hidden>
  <p>This site uses Google Analytics cookies to count visits. They load only if you accept.</p>
  <div class="consent-actions"><button class="button alt" type="button" data-consent="no">Decline</button><button class="button" type="button" data-consent="yes">Accept</button></div>
</div>
<script>(function(){var K='yass-consent',box=document.getElementById('consent'),c=null;try{c=localStorage.getItem(K)}catch(e){}
function clear(){document.cookie.split(';').forEach(function(p){var n=p.split('=')[0].trim();if(n.indexOf('_ga')===0||n==='_gid'||n.indexOf('_gcl')===0){var h=location.hostname.split('.');for(var i=0;i<h.length-1;i++){document.cookie=n+'=; Max-Age=0; path=/; domain=.'+h.slice(i).join('.')}document.cookie=n+'=; Max-Age=0; path=/'}})}
box.addEventListener('click',function(ev){var b=ev.target.closest('[data-consent]');if(!b)return;var v=b.getAttribute('data-consent');try{localStorage.setItem(K,v)}catch(e){}box.hidden=true;if(v==='yes'){window.yassTags()}else if(window.yassTagsOn){clear();location.reload()}});
document.addEventListener('click',function(ev){if(ev.target.closest('[data-consent-open]')){ev.preventDefault();box.hidden=false;box.querySelector('[data-consent="yes"]').focus()}});
if(!c&&!navigator.globalPrivacyControl)box.hidden=false})();</script>
"""


def head(title, desc, path, ld):
    url = BASE + path
    canon = "" if path == "/404" else f'  <link rel="canonical" href="{url}">\n'
    blocks = "".join(
        '\n  <script type="application/ld+json">' + json.dumps(x, ensure_ascii=False) + "</script>" for x in ld
    )
    return f"""<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
{GTM}  <title>{e(title)}</title>
  <meta name="description" content="{e(desc)}">
  <meta name="robots" content="{"noindex" if path == "/404" else ROBOTS}">
{canon}  <meta name="color-scheme" content="light">
  <meta name="theme-color" content="#ffffff">
  <meta property="og:type" content="article">
  <meta property="og:site_name" content="yass by prlabs">
  <meta property="og:title" content="{e(title)}">
  <meta property="og:description" content="{e(desc)}">
  <meta property="og:url" content="{url}">
  <meta property="og:image" content="{BASE}/og.png?v=1">
  <meta property="og:image:secure_url" content="{BASE}/og.png?v=1">
  <meta property="og:image:type" content="image/png">
  <meta property="og:image:width" content="1200">
  <meta property="og:image:height" content="630">
  <meta property="og:image:alt" content="yass: every AI agent, its own sandbox.">
  <meta name="twitter:card" content="summary_large_image">
  <meta name="twitter:title" content="{e(title)}">
  <meta name="twitter:description" content="{e(desc)}">
  <meta name="twitter:image" content="{BASE}/og.png?v=1">
  <meta name="twitter:image:alt" content="yass: every AI agent, its own sandbox.">
  <link rel="icon" href="/favicon.svg?v=2" type="image/svg+xml">
  <link rel="apple-touch-icon" href="/apple-touch-icon.png?v=2">
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
  <link href="https://fonts.googleapis.com/css2?family=Instrument+Serif:ital@0;1&family=JetBrains+Mono:wght@400;500&family=Public+Sans:wght@400;500;600;700&display=swap" rel="stylesheet">{blocks}
  <style>{STYLES}{EXTRA}  </style>
</head>
<body>
<div class="oss-bar" id="oss-bar">yass is open source.<a href="https://github.com/PRLabsInc/yass"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round" aria-hidden="true"><path d="M12 3l2.8 5.7 6.2.9-4.5 4.4 1.1 6.2L12 17.3 6.4 20.2l1.1-6.2L3 9.6l6.2-.9z"/></svg>Star on GitHub &rarr;</a><button type="button" aria-label="Dismiss" onclick="this.parentNode.hidden=true;try{{localStorage.setItem('yass-oss-bar','1')}}catch(e){{}}">&times;</button></div>
<script>try{{if(localStorage.getItem('yass-oss-bar'))document.getElementById('oss-bar').hidden=true}}catch(e){{}}</script>
<header class="site-header">
  <div class="wrap">
    <a class="brand" href="/" aria-label="yass by prlabs"><img class="logo" src="/yass-logo.svg" alt="yass" width="64" height="21"><span>by prlabs</span></a>
    <nav>
      <a class="wide" href="/#mcp">Connect</a>
      <a class="wide" href="/#playback">Playback</a>
      <a class="wide" href="/#mac">Mac app</a>
      <a class="wide" href="/#isolation">Isolation</a>
      <a href="/compare">Compare</a>
      <a class="button" href="/#install">Install</a>
    </nav>
  </div>
</header>
<main>
"""


def foot():
    return """
  <section class="cta dark">
    <div class="wrap">
      <h2>Your laptop runs the terminal. <em>Your server runs the agents.</em></h2>
      <p>Install yass, point it at a server, add it to Claude Code or Codex, and ask for your first sandbox.</p>
      <div class="install-bar">
        <code data-copy>curl -fsSL https://yass.prlabs.si/install.sh | sh</code>
        <button class="button" type="button" data-copy-btn>Copy</button>
      </div>
    </div>
  </section>
</main>
<footer>
  <div class="wrap">
    <div>© 2026 <a href="https://prlabs.si/">prlabs, Inc.</a></div>
    <div class="links">
      <a href="/">Home</a>
      <a href="/compare">Compare</a>
      <a href="/#faq">FAQ</a>
      <a href="https://github.com/PRLabsInc/yass">GitHub</a>
      <a href="#consent" data-consent-open>Cookies</a>
    </div>
  </div>
</footer>
{CONSENT}<script>
  document.querySelectorAll('[data-copy-btn]').forEach(function (btn) {
    btn.addEventListener('click', function () {
      var code = btn.parentElement.querySelector('[data-copy]');
      navigator.clipboard.writeText(code.textContent.trim()).then(function () {
        btn.textContent = 'Copied';
        setTimeout(function () { btn.textContent = 'Copy'; }, 1600);
      });
    });
  });
  document.querySelectorAll('[data-filter]').forEach(function (btn) {
    btn.addEventListener('click', function () {
      var f = btn.getAttribute('data-filter');
      document.querySelectorAll('[data-filter]').forEach(function (b) { b.setAttribute('aria-pressed', b === btn ? 'true' : 'false'); });
      document.querySelectorAll('.card[data-kind]').forEach(function (c) {
        var tags = c.getAttribute('data-kind').split(' ');
        c.hidden = !(f === 'all' || tags.indexOf(f) !== -1);
      });
    });
  });
</script>
</body>
</html>
""".replace("{CONSENT}", CONSENT)


def cell(v, refs, label, ours=False):
    text, src = fact(v)
    cls = ' class="ours"' if ours else ""
    if not text or text.lower() == "not published":
        return f'<td{cls} data-l="{e(label)}"><span class="np">Not published</span></td>'
    sup = ""
    for one in src if isinstance(src, list) else ([src] if src else []):
        if one not in refs:
            refs.append(one)
        n = refs.index(one) + 1
        sup += f'<sup><a href="#src-{n}" aria-label="Source {n}">[{n}]</a></sup>'
    return f'<td{cls} data-l="{e(label)}">{e(text)}{sup}</td>'


def faq_ld(qs):
    return {
        "@context": "https://schema.org",
        "@type": "FAQPage",
        "mainEntity": [
            {"@type": "Question", "name": q, "acceptedAnswer": {"@type": "Answer", "text": a}} for q, a in qs
        ],
    }


def crumbs_ld(items):
    return {
        "@context": "https://schema.org",
        "@type": "BreadcrumbList",
        "itemListElement": [
            {"@type": "ListItem", "position": i + 1, "name": n, "item": BASE + p} for i, (n, p) in enumerate(items)
        ],
    }


def yass_ld(d):
    return {
        "@context": "https://schema.org",
        "@type": "SoftwareApplication",
        "name": "yass",
        "url": BASE + "/",
        "applicationCategory": "DeveloperApplication",
        "operatingSystem": "Linux, macOS",
        "description": d["yass"]["summary"],
        "softwareVersion": d["yass"]["version"],
        "downloadUrl": BASE + "/install.sh",
        "featureList": d["yass"]["features"],
        "publisher": {"@type": "Organization", "name": "prlabs, Inc.", "url": "https://prlabs.si/"},
    }


def vs_page(d, c, others):
    y = d["yass"]
    name = c["name"]
    title = f"yass vs {name}: {c['kind_label']} compared"
    desc = c["answer_short"] + " Compared side by side."
    path = f"/vs/{c['slug']}"
    refs = []
    rows = "".join(
        f'<tr><th scope="row">{e(label)}</th>{cell(y[k], [], "yass", True)}{cell(c.get(k), refs, name)}</tr>'
        for k, label in ROWS
    )
    srcs = "".join(f'<li id="src-{i + 1}"><a href="{e(s)}" rel="nofollow noopener" target="_blank">{e(s)}</a></li>' for i, s in enumerate(refs))
    qs = [(q, a) for q, a in c["faq"]] + [("Where do my API keys live with yass?", y["keys"]), ("Can I see what an agent did in a yass sandbox?", y["playback"])]
    faq_html = "".join(f'<div class="item faq-item"><h3>{e(q)}</h3><p>{e(a)}</p></div>' for q, a in qs)
    pick_them = "".join(f"<li>{e(x)}</li>" for x in c["pick_them"])
    pick_yass = "".join(f"<li>{e(x)}</li>" for x in c["pick_yass"])
    more = "".join(
        f'<a href="/vs/{o["slug"]}"><img src="/logos/{o["logo"]}" alt="" width="16" height="16" loading="lazy">yass vs {e(o["name"])}</a>'
        for o in others
    )
    ld = [
        crumbs_ld([("yass", "/"), ("Compare", "/compare"), (f"yass vs {name}", path)]),
        faq_ld(qs),
        {
            "@context": "https://schema.org",
            "@type": "WebPage",
            "name": title,
            "description": desc,
            "url": BASE + path,
            "dateModified": d["checked"],
            "about": [{"@type": "SoftwareApplication", "name": "yass", "url": BASE + "/"}, {"@type": "SoftwareApplication", "name": name, "url": c["homepage"]}],
        },
    ]
    return head(title, desc, path, ld) + f"""
  <section class="hero cmp-hero">
    <div class="wrap">
      <nav class="crumbs" aria-label="Breadcrumb"><a href="/compare">Compare</a> / yass vs {e(name)}</nav>
      <div class="vs-logos"><span class="lg ys"><img src="/yass-logo.svg" alt="yass" width="40" height="13"></span><b>vs</b><span class="lg"><img src="/logos/{c['logo']}" alt="{e(name)}" width="34" height="34"></span></div>
      <h1>yass vs <em>{e(name)}</em></h1>
      <p class="answer">{e(c['answer'])}</p>
      <p class="checked">Checked against {e(name)}'s own public pages on {e(d['checked_human'])}.</p>
    </div>
  </section>

  <section class="sec">
    <div class="wrap">
      <div class="sec-head">
        <h2>Side by side.</h2>
        <p>Every {e(name)} fact links to the page we read it on. Prices change, so check the source before you buy.</p>
      </div>
      <div class="tbl-wrap">
        <table class="cmp">
          <thead><tr><th scope="col"></th><th scope="col"><span class="hd"><img src="/favicon.svg" alt="">yass</span></th><th scope="col"><span class="hd"><img src="/logos/{c['logo']}" alt="">{e(name)}</span></th></tr></thead>
          <tbody>{rows}</tbody>
        </table>
      </div>
      <div class="sources">Sources<ol>{srcs}</ol></div>
    </div>
  </section>

  <section class="sec" id="fit">
    <div class="wrap">
      <div class="sec-head"><h2>Which one <em>fits you</em>?</h2></div>
      <div class="fit">
        <div class="ours"><h3>Pick yass when</h3><ul>{pick_yass}</ul></div>
        <div><h3>Pick {e(name)} when</h3><ul>{pick_them}</ul></div>
      </div>
    </div>
  </section>

  <section class="sec" id="faq">
    <div class="wrap">
      <div class="sec-head"><h2>Questions.</h2></div>
      <div class="grid-2">{faq_html}</div>
    </div>
  </section>

  <section class="sec">
    <div class="wrap">
      <div class="sec-head"><h2>More comparisons.</h2></div>
      <div class="more"><a href="/compare">All comparisons</a>{more}</div>
    </div>
  </section>
""" + foot()


def mcp_short(c):
    v, _ = fact(c.get("mcp"))
    if v.startswith("Yes"):
        return "Yes"
    if v.startswith("Had one"):
        return "Archived"
    if not v or v.lower() == "not published":
        return "Not published"
    return "Partly"


def mcp_faq(comps):
    yes = [c["name"] for c in comps if mcp_short(c) == "Yes"]
    none = [c["name"] for c in comps if mcp_short(c) == "Not published"]
    a = "yass does: run yass mcp and Claude Code, Codex or Cursor get 33 tools to create, run, fork, snapshot, play back and delete sandboxes on your own server. "
    a += "Of the hosted and open-source sandboxes we compare, " + ", ".join(yes[:-1]) + " and " + yes[-1] + " publish an official MCP server. "
    a += "E2B's is archived, boat.dev's only reads its docs, Cloudflare offers one for Containers rather than the Sandbox SDK, and " + ", ".join(none[:-1]) + " and " + none[-1] + " don't publish one."
    return ("Which AI sandboxes have an MCP server?", a)


def hub(d, comps):
    title = f"yass vs {len(comps)} AI agent sandboxes, compared"
    desc = f"yass next to {len(comps)} AI agent sandboxes, including E2B, Daytona, Modal and Vercel Sandbox: isolation, pricing, hosting, open source and MCP servers."
    path = "/compare"
    chips = [("all", "All"), ("hosted", "Hosted"), ("self-hosted", "Self-hosted"), ("open-source", "Open source"), ("gpu", "GPUs"), ("mcp", "MCP server")]
    chips_html = "".join(f'<button type="button" data-filter="{k}" aria-pressed="{"true" if k == "all" else "false"}">{v}</button>' for k, v in chips)
    cards = ""
    for c in comps:
        iso, _ = fact(c.get("isolation"))
        pr, _ = fact(c.get("pricing"))
        iso = "" if iso.lower() == "not published" else iso
        pr = "" if pr.lower() == "not published" else pr
        kinds = c["tags"] + (["mcp"] if mcp_short(c) == "Yes" else [])
        cards += f"""<a class="card" href="/vs/{c['slug']}" data-kind="{' '.join(kinds)}">
          <div class="top"><img src="/logos/{c['logo']}" alt="" width="28" height="28" loading="lazy"><h3>{e(c['name'])}</h3><span class="tag">{e(c['tag_label'])}</span></div>
          <p>{e(c['what_it_is'])}</p>
          <dl><dt>Isolation</dt><dd>{e(iso or 'Not published')}</dd><dt>Pricing</dt><dd>{e(pr or 'Not published')}</dd><dt>MCP server</dt><dd>{e(mcp_short(c))}</dd></dl>
          <span class="go">yass vs {e(c['name'])} →</span>
        </a>"""
    qs = d["hub_faq"] + [mcp_faq(comps)]
    faq_html = "".join(f'<div class="item faq-item"><h3>{e(q)}</h3><p>{e(a)}</p></div>' for q, a in qs)
    ld = [
        crumbs_ld([("yass", "/"), ("Compare", path)]),
        faq_ld(qs),
        yass_ld(d),
        {
            "@context": "https://schema.org",
            "@type": "ItemList",
            "name": title,
            "itemListElement": [
                {"@type": "ListItem", "position": i + 1, "name": f"yass vs {c['name']}", "url": BASE + f"/vs/{c['slug']}"} for i, c in enumerate(comps)
            ],
        },
    ]
    return head(title, desc, path, ld) + f"""
  <section class="hero cmp-hero">
    <div class="wrap">
      <h1>yass and the <em>AI sandbox</em> field.</h1>
      <p class="answer">{e(d['hub_answer'])}</p>
      <p class="checked">{len(comps)} products, each checked against its own public pages on {e(d['checked_human'])}.</p>
    </div>
  </section>

  <section class="sec">
    <div class="wrap">
      <div class="chips" role="group" aria-label="Filter">{chips_html}</div>
      <div class="cards">{cards}</div>
    </div>
  </section>

  <section class="sec" id="faq">
    <div class="wrap">
      <div class="sec-head"><h2>Questions.</h2></div>
      <div class="grid-2">{faq_html}</div>
    </div>
  </section>
""" + foot()


def notfound():
    return head("Page not found | yass", "This page doesn't exist.", "/404", []) + """
  <section class="hero cmp-hero">
    <div class="wrap">
      <h1>This page <em>doesn't exist</em>.</h1>
      <p class="answer">Try the <a href="/">home page</a> or <a href="/compare">all comparisons</a>.</p>
    </div>
  </section>
""" + foot()


def home(d):
    p = os.path.join(SITE, "index.html")
    s = open(p, encoding="utf-8").read()
    s = re.sub(r'<meta name="robots" content="[^"]*">', f'<meta name="robots" content="{ROBOTS}">', s)
    s = re.sub(r'\n  <link rel="canonical"[^>]*>', "", s)
    s = re.sub(r'\n  <script type="application/ld\+json" id="ld-home">.*?</script>', "", s, flags=re.S)
    qs = []
    for q, a in re.findall(r'<div class="item faq-item"><h3>(.*?)</h3><p>(.*?)</p></div>', s, re.S):
        a = re.sub(r"<svg.*?</svg>", "", a, flags=re.S)
        qs.append((html.unescape(re.sub(r"<[^>]+>", "", q)).strip(), " ".join(html.unescape(re.sub(r"<[^>]+>", "", a)).split())))
    ld = [yass_ld(d), faq_ld(qs)]
    tag = '\n  <link rel="canonical" href="' + BASE + '/">' + '\n  <script type="application/ld+json" id="ld-home">' + json.dumps(ld, ensure_ascii=False) + "</script>"
    s = s.replace('\n  <link rel="icon"', tag + '\n  <link rel="icon"', 1)
    open(p, "w", encoding="utf-8").write(s)


def sitemap(comps, date):
    urls = ["/", "/compare"] + [f"/vs/{c['slug']}" for c in comps]
    body = "".join(f"<url><loc>{BASE}{u}</loc><lastmod>{date}</lastmod></url>" for u in urls)
    return f'<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">{body}</urlset>\n'


def llms(d, comps):
    lines = [
        "# yass",
        "",
        "> " + d["yass"]["summary"],
        "",
        "Install: curl -fsSL https://yass.prlabs.si/install.sh | sh",
        "Source: https://github.com/PRLabsInc/yass (open source, Apache-2.0)",
        "",
        "Agent Playback: https://yass.prlabs.si/#playback records every command an agent sends to a sandbox with its output and the files it changed; shows which step wrote each line; readable by another agent over MCP; a run exports as one HTML, Markdown or JSON file with `yass playback <sandbox> --export run.html`.",
        "Mac app: https://yass.prlabs.si/#mac shows every sandbox live and a Playback of what an agent did. Download: https://yass-2rn.pages.dev/mac/yass-arm64.dmg",
        "",
        "## Use yass from your agent (MCP)",
        "",
        "yass ships a stdio MCP server, started with `yass mcp`. Add it once:",
        "",
        "- Claude Code: `claude mcp add --scope user yass -- yass mcp`",
        "- Codex: `codex mcp add yass -- yass mcp`",
        '- Cursor: in ~/.cursor/mcp.json, `{"mcpServers": {"yass": {"command": "yass", "args": ["mcp"]}}}`',
        "",
        "Tools for sandboxes:",
        "",
    ] + [f"- `{n}`: {t}" for n, t in d["yass"]["mcp_tools"]] + [
        "",
        "Tools for sandboxes started with --browser:",
        "",
    ] + [f"- `{n}`: {t}" for n, t in d["yass"]["mcp_browser_tools"]] + [
        "",
        "## Updating",
        "",
        "- `yass update --check`: say whether a newer release is out",
        "- `yass update`: download the latest release, verify its SHA-256 checksum and replace yass in place",
        "- `yass update --server`: install the matching yassd on your server and restart it; running sandboxes keep running",
        "- `yass status` warns when the CLI and the server run different versions",
        "",
        "## Pages",
        "",
        f"- [Home]({BASE}/): what yass is, how it works, isolation, numbers, FAQ",
        f"- [Compare]({BASE}/compare): yass next to {len(comps)} AI agent sandbox products",
        "",
        "## Comparisons",
        "",
    ]
    lines += [f"- [yass vs {c['name']}]({BASE}/vs/{c['slug']}): {c['answer_short']}" for c in comps]
    return "\n".join(lines) + "\n"


def robots(indexable):
    if not indexable:
        return "User-agent: *\nAllow: /\n"
    return f"""User-agent: *
Allow: /

User-agent: GPTBot
Allow: /

User-agent: OAI-SearchBot
Allow: /

User-agent: ChatGPT-User
Allow: /

User-agent: ClaudeBot
Allow: /

User-agent: Claude-SearchBot
Allow: /

User-agent: PerplexityBot
Allow: /

User-agent: Google-Extended
Allow: /

Sitemap: {BASE}/sitemap.xml
"""


def main():
    global STYLES, ROBOTS
    STYLES = styles()
    d = json.load(open(DATA, encoding="utf-8"))
    ROBOTS = "index, follow, max-snippet:-1, max-image-preview:large" if d.get("indexable") else "noindex, nofollow"
    comps = sorted(d["competitors"], key=lambda c: c["name"].lower())
    for c in comps:
        others = [o for o in comps if o["slug"] != c["slug"]]
        os.makedirs(os.path.join(SITE, "vs"), exist_ok=True)
        open(os.path.join(SITE, "vs", c["slug"] + ".html"), "w", encoding="utf-8").write(vs_page(d, c, others))
    open(os.path.join(SITE, "compare.html"), "w", encoding="utf-8").write(hub(d, comps))
    open(os.path.join(SITE, "404.html"), "w", encoding="utf-8").write(notfound())
    home(d)
    open(os.path.join(SITE, "sitemap.xml"), "w", encoding="utf-8").write(sitemap(comps, d["checked"]))
    open(os.path.join(SITE, "llms.txt"), "w", encoding="utf-8").write(llms(d, comps))
    open(os.path.join(SITE, "robots.txt"), "w", encoding="utf-8").write(robots(d.get("indexable")))
    print(f"built {len(comps)} comparison pages", file=sys.stderr)


if __name__ == "__main__":
    main()
