#!/usr/bin/env python3
"""Pin the cloud clusters to an image build (TRD §13.3, plan task K6.5).

Rewrites the digests in platform/clusters/*-dev/images.yaml and
*-dev/money-out/images.yaml to what a tag of each image points at in GHCR,
and prints the changed ones, "<image> <old> <new>" with the digests.
images.yml runs it after a build of main and opens the pull request; by hand
it does the same for any tag, e.g. to go back to an earlier build.

Usage: cloud-digests.py [TAG]      (default: main; e.g. main-<sha7>-<time>)
The packages are public: no login.
"""
import glob
import json
import os
import re
import sys
import urllib.request

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
INDEX = "application/vnd.oci.image.index.v1+json"
PIN = re.compile(r"(- name: ghcr\.io/([a-z0-9-]+/[a-z0-9-]+)\n\s+digest: )(sha256:[0-9a-f]{64})")


def digest(image, tag):
    """The digest of the multi-platform index a tag points at."""
    with urllib.request.urlopen(f"https://ghcr.io/token?scope=repository:{image}:pull", timeout=30) as r:
        token = json.load(r)["token"]
    req = urllib.request.Request(f"https://ghcr.io/v2/{image}/manifests/{tag}", method="HEAD",
                                 headers={"Authorization": f"Bearer {token}", "Accept": INDEX})
    with urllib.request.urlopen(req, timeout=30) as r:
        if r.headers["Content-Type"] != INDEX:
            sys.exit(f"ghcr.io/{image}:{tag} is a {r.headers['Content-Type']}, not a multi-platform index")
        return r.headers["Docker-Content-Digest"]


def main():
    tag = sys.argv[1] if len(sys.argv) > 1 else "main"
    files = sorted(glob.glob(os.path.join(ROOT, "platform/clusters/*-dev/images.yaml"))
                   + glob.glob(os.path.join(ROOT, "platform/clusters/*-dev/money-out/images.yaml")))
    texts = {}
    for f in files:
        with open(f, encoding="utf-8") as h:
            texts[f] = h.read()
    # Every digest first: a tag that lacks one image changes no file.
    want = {i: digest(i, tag) for i in sorted({m[1] for t in texts.values() for m in PIN.findall(t)})}
    if not want:
        sys.exit("no pinned image found")
    changed = set()
    for f, text in texts.items():
        def pin(m):
            if m[3] != want[m[2]]:
                changed.add((f"ghcr.io/{m[2]}", m[3], want[m[2]]))
            return m[1] + want[m[2]]
        new = PIN.sub(pin, text)
        if new != text:
            with open(f, "w", encoding="utf-8") as h:
                h.write(new)
    for line in sorted(changed):
        print(*line)


if __name__ == "__main__":
    main()
