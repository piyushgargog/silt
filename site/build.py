"""Render the public guides from the same Markdown shipped with Silt."""
import html
from html.parser import HTMLParser
from urllib.parse import urlsplit
import json
import re
import shutil
import sys
from pathlib import Path

import markdown

site = Path(__file__).resolve().parent
out = Path(sys.argv[1]).resolve()
if site == out or site in out.parents:
    raise SystemExit("Choose a build directory outside site/")
docs = out / "docs"
docs.mkdir(exist_ok=True, parents=True)
for name in ("README.md","install.sh","install.ps1","AGENTS.md","llms.txt","skills/siltpm/SKILL.md"):
    dest = out / name
    dest.parent.mkdir(exist_ok=True, parents=True)
    shutil.copyfile(site.parent / name, dest)
for f in site.iterdir():
    if f.is_file() and f.suffix in {".js", ".css", ".svg", ".html", ".woff2", ".txt"}:
        shutil.copyfile(f, out / f.name)

guides = {
    "start": "Quickstart", "install": "Installation", "commands": "Commands",
    "vcs": "Version control", "agents-and-mcp": "Agents & MCP",
    "team-sync": "Team sync", "operations": "Operations", "release": "Release notes", "capability-audit": "Capability audit",
}
for file in sorted((site.parent / "docs").glob("*.md")):
    guides.setdefault(file.stem, file.stem.replace("-", " ").title())


def link(key):
    return "index.html" if key == "start" else key + ".html"


def plain(s):
    return " ".join(html.unescape(re.sub("<[^>]+>", " ", s)).split())


home = (site / "index.html").read_text(encoding="utf8")
prefix, rest = home.split("<main>")
template = prefix + "@BODY@" + rest[rest.index("<footer>"):]
labs = template.replace("@BODY@", (site / "labs.html").read_text(encoding="utf8"))
labs = labs.replace("</head>", '<link rel="stylesheet" href="style.css"><script defer src="app.js"></script></head>')
(out / "labs.html").write_text(re.sub("<title>.*?</title>", "<title>Silt Labs</title>", labs), encoding="utf8")
template = re.sub(r'(href|src)="(?!https:)', r'\1="../', template)
index = []
for key, label in guides.items():
    path = site.parent / "docs" / ("releases/v0.1.3.md" if key == "release" else key + ".md")
    source = path.read_text(encoding="utf8")
    shutil.copyfile(path, docs / (key + ".md"))
    md = markdown.Markdown(extensions=["fenced_code", "tables", "toc", "sane_lists"])
    body = md.convert(source)
    body = body.replace('href="../packaging/', 'href="https://github.com/piyushgargog/silt/blob/main/packaging/')
    for name in guides:
        body = body.replace('href="' + name + '.md', 'href="' + link(name))
    toc = []
    pieces = re.split(r'<h([123]) id="([^"]+)">(.*?)</h\1>', body)
    for level, anchor, title, text in zip(*[pieces[i::4] for i in range(1, 5)]):
        title = plain(title)
        index.append(["docs/" + link(key) + "#" + anchor, label + " / " + title, plain(text)])
        if level == "2":
            toc.append(f'<a href="#{anchor}">{html.escape(title)}</a>')
    nav = "".join(f'<a href="{link(k)}" aria-current="{str(k==key).lower()}">{html.escape(v)}</a>'
                  for k, v in guides.items())
    body = body.replace("<table>", '<div class="table"><table>').replace("</table>", "</table></div>")
    keys = list(guides)
    next_key = keys[(keys.index(key)+1) % len(keys)]
    main = f"""<main class="reader wrap"><aside><b>Documentation</b>{nav}</aside>
    <article><div class="eyebrow">Silt / {html.escape(label)}</div>
    <div class="source"><button id="copyGuide">Copy for agent</button><a href="{key}.md">Markdown &#8599;</a></div>{body}
    <a class="more" href="{link(next_key)}">Next &rarr; {html.escape(guides[next_key])}</a></article>
    <aside><b>On this page</b>{''.join(toc)}</aside></main>"""
    page = re.sub("<title>.*?</title>", f"<title>{html.escape(label)} | Silt Docs</title>", template)
    page = page.replace("</head>", f'<link rel="alternate" type="text/markdown" href="{key}.md"></head>')
    (docs / link(key)).write_text(page.replace("@BODY@", main), encoding="utf8")
(out / "search.json").write_text(json.dumps(index, ensure_ascii=False), encoding="utf8")
print(f"Rendered {len(guides)} guides and {len(index)} searchable sections")
# Catch broken internal navigation before the Pages artifact is uploaded.
class Navigation(HTMLParser):
    def __init__(self):
        super().__init__()
        self.links = []
        self.ids = set()

    def handle_starttag(self, tag, attrs):
        for key, value in attrs:
            if key == "id":
                self.ids.add(value)
            if key in ("href", "src") and value and not urlsplit(value).scheme:
                self.links.append(value)


pages = {}
for page in [out / "index.html", out / "labs.html", *(docs / link(k) for k in guides)]:
    parsed = Navigation()
    parsed.feed(page.read_text(encoding="utf8"))
    pages[page] = parsed
pages[out / "index.html"].links.extend(row[0] for row in index)
for source in ("llms.txt", "AGENTS.md", "skills/siltpm/SKILL.md"):
    parsed = Navigation()
    parsed.links = re.findall(r"\]\(([^)]+)\)", (out / source).read_text(encoding="utf8"))
    parsed.links = [href for href in parsed.links if not urlsplit(href).scheme]
    pages[out / source] = parsed
for page, parsed in pages.items():
    for href in parsed.links:
        ref = urlsplit(href)
        target = (page.parent / ref.path).resolve() if ref.path else page
        if target.is_dir():
            target = target / "index.html"
        if not target.is_relative_to(out) or not target.is_file():
            raise SystemExit(f"Missing file in {page.name}: {href}")
        if ref.fragment and (target not in pages or ref.fragment not in pages[target].ids):
            raise SystemExit(f"Missing section in {page.name}: {href}")
print(f"Checked {sum(len(page.links) for page in pages.values())} local references")
