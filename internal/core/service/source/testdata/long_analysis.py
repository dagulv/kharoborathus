"""Build a labeled Jev sample from public WordPress articles. Write JSON to stdout."""
import html
import json
import sys
import urllib.parse
import urllib.request

# Each article should qualify on reasoning alone, without the primary-source exception.
articles = [
    "https://ekonomistas.se/2026/09/11/ska-de-rika-betala-mer-i-skatt/",
    "https://ekonomistas.se/2026/07/24/ai-can-make-society-richer-if-politics-doesnt-get-in-the-way/",
    "https://ekonomistas.se/2026/05/15/hur-ska-vi-minska-varat-diktatorberoende/",
    "https://ekonomistas.se/2025/11/17/svenska-hushalls-skulder-ar-inte-for-hoga-se-pa-soliditet-och-likviditet-inte-skuldkvoten/",
    "https://ekonomistas.se/2025/11/13/slopa-reavinstskatten-nej-gor-den-rattvis-istallet/",
    "https://investerarfysikern.se/2026/08/risk-for-en-global-skuldkris/",
    "https://investerarfysikern.se/2025/08/dags-for-ett-likaviktat-globalsparande/",
    "https://investerarfysikern.se/2025/08/amerikansk-vinsttillvaxt-atergar-till-medelvardet/",
    "https://investerarfysikern.se/2025/03/bostaden-som-investering-vid-ett-hogre-rantelage/",
    "https://investerarfysikern.se/2024/11/svenskt-globalsparande-har-lett-till-en-billigare-stockholmsbors-och-krona/"
]

sample = []
for host in sorted({urllib.parse.urlsplit(url).hostname for url in articles}):
    urls = [url for url in articles if urllib.parse.urlsplit(url).hostname == host]
    query = urllib.parse.urlencode({
        "slug": ",".join(url.rstrip("/").split("/")[-1] for url in urls),
        "_fields": "title,link,content",
        "per_page": len(urls),
    })
    with urllib.request.urlopen(f"https://{host}/wp-json/wp/v2/posts?{query}", timeout=30) as response:
        posts = {post["link"]: post for post in json.load(response)}
    for url in urls:
        post = posts[url]
        sample.append({
            "title": html.unescape(post["title"]["rendered"]),
            "url": url,
            "html": post["content"]["rendered"],
            "accept": True,
            "wantPath": "analysis",
        })

json.dump(sample, sys.stdout, ensure_ascii=False)
