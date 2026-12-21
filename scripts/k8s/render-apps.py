#!/usr/bin/env python3
"""Renders the ResourceSet `apps` (platform/clusters/local/apps.yaml) offline
and checks the image automation (plan K3.5), in make k8s-lint:

  1. every ghcr.io/dydanz image the overlays local/migrations, local/core
     and local/money-out deploy has an input provider image-NAME (image-automation/images.yaml)
     that follows only the main tag, and every provider is used;
  2. image_automation enabled, no pins: each Kustomization pins each of its
     images to its provider's digest (tag main);
  3. with pins (a tag and a digest): the pinned images use the pin, the others
     still follow main; the committed pins.yaml renders too;
  4. image_automation disabled (and apps_overlay ci): no images, so the
     overlays' own tags (images loaded into kind) stand;
  5. money_out (K3.6): enabled renders apps-money-out after apps-core, with
     bank C's callback address substituted (K5.3: the bank simulators are
     containers on the partner network, no Kustomization); disabled doesn't
     render it, so Flux prunes it;
  6. every rendering validates with kubeconform -strict;
  7. zone tenants (K4.4, scripts/k8s/tenants.py): each zone's Kustomization
     runs as its namespace's deployer, which can only write there.

The providers are replaced by Static ones with made-up digests (flux-operator
build rset --inputs-from-provider). Flux's own variables are substituted the
way Flux does (only NAME:=DEFAULT forms are allowed here).
Needs flux-operator, kustomize, kubeconform and PyYAML on PATH.
"""
import os
import re
import subprocess
import sys
import tempfile

import yaml

import tenants  # scripts/k8s/tenants.py (K4.4)

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
CLUSTER = os.path.join(ROOT, "platform/clusters/local")
PREFIX = "ghcr.io/dydanz/"
SCHEMAS = os.environ.get("CRD_SCHEMAS", "https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json")
K8S_VERSION = os.environ.get("K8S_VERSION", "1.37.0")
fail = False


def ok(msg):
    print(f"ok   {msg}")


def bad(msg):
    global fail
    print(f"FAIL {msg}")
    fail = True


def substitute(text, values):
    def repl(m):
        name, default = m.group(1), m.group(2)
        return values.get(name, default)
    out = re.sub(r"\$\{([a-z_]+):=([^}]*)\}", repl, text)
    left = re.findall(r"\$\{?[A-Za-z_]", out)
    if left:
        raise SystemExit(f"FAIL apps.yaml has a Flux variable without a default, or a stray dollar sign: {left}")
    return out


def overlay_images(path):
    out = subprocess.run(["kustomize", "build", os.path.join(ROOT, path)], check=True, capture_output=True, text=True).stdout
    imgs = set()
    for doc in yaml.safe_load_all(out):
        if not doc:
            continue
        spec = doc.get("spec", {}).get("template", {}).get("spec", {})
        for c in spec.get("initContainers", []) + spec.get("containers", []):
            ref = c["image"]
            if ref.startswith(PREFIX):
                imgs.add(ref[len(PREFIX):].split(":")[0].split("@")[0])
    return imgs


def build(rs_text, providers, tmp, label):
    rs_file = os.path.join(tmp, f"rs-{label}.yaml")
    with open(rs_file, "w") as f:
        f.write(rs_text)
    cmd = ["flux-operator", "build", "rset", "-f", rs_file]
    if providers is not None:
        prov_file = os.path.join(tmp, f"providers-{label}.yaml")
        with open(prov_file, "w") as f:
            yaml.safe_dump_all(providers, f)
        cmd += ["--inputs-from-provider", prov_file]
    r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode != 0:
        bad(f"{label}: flux-operator build rset: {r.stderr.strip() or r.stdout.strip()}")
        return {}
    kc = subprocess.run(["kubeconform", "-strict", "-summary", "-kubernetes-version", K8S_VERSION,
                         "-schema-location", "default", "-schema-location", SCHEMAS],
                        input=r.stdout, capture_output=True, text=True)
    if kc.returncode != 0:
        bad(f"{label}: kubeconform\n{kc.stdout}{kc.stderr}")
    else:
        ok(f"{label}: {kc.stdout.strip().splitlines()[-1]}")
    return {d["metadata"]["name"]: d for d in yaml.safe_load_all(r.stdout) if d}


def images_of(ks):
    return {i["name"][len(PREFIX):]: i for i in ks.get("spec", {}).get("images", [])}


def main():
    with open(os.path.join(CLUSTER, "apps.yaml")) as f:
        raw = f.read()
    rs = [d for d in yaml.safe_load_all(raw) if d and d.get("kind") == "ResourceSet"]
    if len(rs) != 1 or rs[0]["metadata"]["name"] != "apps":
        raise SystemExit("FAIL apps.yaml must hold one ResourceSet named apps")
    rs_doc = yaml.safe_dump(rs[0], sort_keys=False)

    with open(os.path.join(CLUSTER, "image-automation/images.yaml")) as f:
        rsips = [d for d in yaml.safe_load_all(f) if d]
    with open(os.path.join(CLUSTER, "image-automation/pins.yaml")) as f:
        pins_rsip = yaml.safe_load(f)

    # 1. coverage and filters
    want = {"migrations": overlay_images("deploy/k8s/overlays/local/migrations"),
            "apps-core": overlay_images("deploy/k8s/overlays/local/core"),
            "apps-money-out": overlay_images("deploy/k8s/overlays/local/money-out")}
    used = set().union(*want.values())
    names = {}
    for p in rsips:
        n = p["metadata"]["name"]
        if not n.startswith("image-"):
            bad(f"provider {n} isn't named image-NAME")
            continue
        img = n[len("image-"):]
        names[img] = p
        spec = p["spec"]
        if spec.get("type") != "OCIArtifactTag" or spec.get("url") != f"oci://{PREFIX}{img}":
            bad(f"{n}: want OCIArtifactTag oci://{PREFIX}{img}")
        flt = spec.get("filter", {})
        tags = ["main", "main-1a2b3c4-1765900000", "sha-1a2b3c4", "latest", "v1.0.0", "mainline"]
        took = [t for t in tags if re.search(flt.get("includeTag", ".*"), t) and not (flt.get("excludeTag") and re.search(flt["excludeTag"], t))]
        if took != ["main"]:
            bad(f"{n}: the filter takes {took}, want only main")
        if flt.get("limit") != 1:
            bad(f"{n}: filter.limit must be 1")
        if p["metadata"].get("labels", {}).get("image-automation.ledger/state") != "enabled":
            bad(f"{n}: label image-automation.ledger/state: enabled missing (the ResourceSet selects by it)")
    if pins_rsip["metadata"].get("labels", {}).get("image-automation.ledger/state") != "enabled" or pins_rsip["spec"].get("type") != "Static":
        bad("pins: must be a Static provider with label image-automation.ledger/state: enabled")
    for key in sorted(set(pins_rsip["spec"].get("defaultValues") or {}) - set(names) - {"about"}):
        bad(f"pins.yaml: {key} isn't an image with a provider (a typo would pin nothing)")
    for img in sorted(used - set(names)):
        bad(f"{PREFIX}{img} is deployed but has no provider image-{img}")
    for img in sorted(set(names) - used):
        bad(f"provider image-{img} follows an image no overlay deploys")
    if not fail:
        ok(f"{len(names)} providers, one per deployed image, each following only main: {', '.join(sorted(names))}")

    digest = {img: "sha256:" + format(i + 1, "x") * 64 for i, img in enumerate(sorted(names))}

    LABEL = {"image-automation.ledger/state": "enabled"}  # the ResourceSet selects by it

    def providers(pins):
        out = []
        for img in sorted(names):
            out.append({"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSetInputProvider",
                        "metadata": {"name": f"image-{img}", "namespace": "flux-system", "labels": LABEL},
                        "spec": {"type": "Static", "defaultValues": {"tag": "main", "digest": digest[img]}}})
        out.append({"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSetInputProvider",
                    "metadata": {"name": "pins", "namespace": "flux-system", "labels": LABEL},
                    "spec": {"type": "Static", "defaultValues": pins}})
        return out

    with tempfile.TemporaryDirectory(dir=os.path.join(ROOT, ".local") if os.path.isdir(os.path.join(ROOT, ".local")) else None) as tmp:
        enabled = substitute(rs_doc, {})
        # 2. no pins (the committed pins.yaml, and an empty one)
        committed = {k: v for k, v in (pins_rsip["spec"].get("defaultValues") or {}).items() if k != "about"}
        for label, pins in (("enabled, no pins", {}), ("enabled, committed pins.yaml", committed)):
            out = build(enabled, providers(pins), tmp, label.replace(" ", "-").replace(",", ""))
            for ks, imgs in want.items():
                got = images_of(out.get(ks, {}))
                for img in sorted(imgs):
                    e = got.get(img)
                    pin = pins.get(img)
                    if pin:
                        good = e and ((pin.startswith("sha256:") and e.get("digest") == pin) or (not pin.startswith("sha256:") and e.get("newTag") == pin and "digest" not in e))
                    else:
                        good = e and e.get("digest") == digest[img] and e.get("newTag") == "main"
                    if not good:
                        bad(f"{label}: {ks} image {img} = {e}")
                if set(got) != imgs:
                    bad(f"{label}: {ks} images {sorted(got)}, want {sorted(imgs)}")
            if not fail:
                ok(f"{label}: {', '.join(want)} pin every image (main@digest{', or the pin' if pins else ''})")
        # 3. a tag pin and a digest pin
        some = sorted(used)
        pins = {some[0]: "main-1a2b3c4-1765900000", some[-1]: "sha256:" + "f" * 64}
        out = build(enabled, providers(pins), tmp, "enabled-with-pins")
        merged = {}
        for ks in want:
            merged.update(images_of(out.get(ks, {})))
        if merged.get(some[0], {}).get("newTag") == pins[some[0]] and "digest" not in merged.get(some[0], {}) \
                and merged.get(some[-1], {}).get("digest") == pins[some[-1]] \
                and all(merged.get(i, {}).get("digest") == digest[i] for i in some[1:-1]):
            ok(f"with pins: {some[0]} on tag {pins[some[0]]}, {some[-1]} on its pinned digest, the rest on main@digest")
        else:
            bad(f"with pins: {merged}")
        # 4. disabled, local and ci, with and without money_out (K3.7: ci has it)
        for overlay, money_out in (("local", "enabled"), ("ci", "enabled"), ("ci", "disabled")):
            text = substitute(rs_doc, {"image_automation": "disabled", "apps_overlay": overlay, "money_out": money_out})
            out = build(text, providers({}), tmp, f"disabled-{overlay}-{money_out}")
            paths = {k: v.get("spec", {}).get("path") for k, v in out.items()}
            expect = {"migrations": f"./deploy/k8s/overlays/{overlay}/migrations", "apps-core": f"./deploy/k8s/overlays/{overlay}/core"}
            if money_out == "enabled":
                expect.update({"apps-money-out": f"./deploy/k8s/overlays/{overlay}/money-out"})
            if any(v.get("spec", {}).get("images") for v in out.values()):
                bad(f"disabled ({overlay}): images set: {[images_of(v) for v in out.values()]}")
            elif paths != expect:
                bad(f"disabled ({overlay}): paths {paths}, want {expect}")
            else:
                ok(f"disabled ({overlay}): no images, the overlays' tags stand ({', '.join(sorted(set(p.split('/')[-1] for p in paths.values())))})")
            for p in expect.values():
                if not os.path.isfile(os.path.join(ROOT, p, "kustomization.yaml")):
                    bad(f"disabled ({overlay}): {p} has no kustomization.yaml")
        # 5. money_out
        out = build(enabled, providers({}), tmp, "money-out-enabled")
        deps = {k: sorted(d["name"] for d in v.get("spec", {}).get("dependsOn", [])) for k, v in out.items()}
        subst = out.get("apps-money-out", {}).get("spec", {}).get("postBuild", {}).get("substitute", {})
        if deps.get("apps-money-out") == ["apps-core"] and "partners" not in out and subst.get("partner_dmz_ip"):
            ok(f"money_out enabled (default): apps-money-out after apps-core, partner_dmz_ip {subst['partner_dmz_ip']}")
        else:
            bad(f"money_out enabled: dependsOn {deps}, substitute {subst}")
        out = build(substitute(rs_doc, {"money_out": "disabled"}), providers({}), tmp, "money-out-disabled")
        if sorted(out) == ["apps-core", "migrations"]:
            ok("money_out disabled: only migrations and apps-core, so Flux prunes apps-money-out")
        else:
            bad(f"money_out disabled: renders {sorted(out)}")
        # 7. zone tenants: the static Kustomizations and the ResourceSet's
        # (money_out enabled, local and ci overlays alike)
        static = []
        for f in ("infrastructure.yaml", "apps.yaml"):
            with open(os.path.join(CLUSTER, f)) as fh:
                static += [d for d in yaml.safe_load_all(fh) if d and d.get("kind") == "Kustomization"]
        rendered = build(enabled, providers({}), tmp, "tenants")
        try:
            tenants.check(static + list(rendered.values()), ok, bad)
        except RuntimeError as e:
            bad(str(e))
    if fail:
        print("render-apps: FAIL")
        sys.exit(1)
    print("render-apps: OK")


if __name__ == "__main__":
    main()
