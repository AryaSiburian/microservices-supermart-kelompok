#!/usr/bin/env python3
"""Pemeriksaan statis manifes k8s/ tanpa kluster (pelengkap, BUKAN pengganti
`kubectl apply --dry-run=client`). Memeriksa konsistensi referensi antar-objek
yang tidak diperiksa skema: selector vs label Pod, nama port, ConfigMap/Secret
key, PVC, Service backend Ingress, tipe Service, dan imagePullPolicy.

Pemakaian (dari root repo):  python3 k8s/scripts/static-check.py
"""
import glob
import os
import sys

import yaml

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
NS = "supermart-k8s"
errors, warns, objs = [], [], []

for path in sorted(glob.glob(os.path.join(ROOT, "*.yaml"))):
    with open(path, encoding="utf-8") as f:
        for doc in yaml.safe_load_all(f):
            if doc:
                objs.append((os.path.basename(path), doc))

by_kind = {}
for fn, o in objs:
    for field in ("apiVersion", "kind", "metadata"):
        if field not in o:
            errors.append(f"{fn}: field '{field}' tidak ada")
    by_kind.setdefault(o["kind"], {})[o["metadata"]["name"]] = o
    if o["kind"] != "Namespace" and o["metadata"].get("namespace") != NS:
        errors.append(f"{fn}: {o['kind']}/{o['metadata']['name']} bukan di namespace {NS}")

cms = by_kind.get("ConfigMap", {})
secrets = by_kind.get("Secret", {})
pvcs = by_kind.get("PersistentVolumeClaim", {})
svcs = by_kind.get("Service", {})
deps = by_kind.get("Deployment", {})


def keys(obj):
    return set((obj.get("data") or {}).keys()) | set((obj.get("stringData") or {}).keys())


for name, d in deps.items():
    spec = d["spec"]
    sel = spec["selector"]["matchLabels"]
    labels = spec["template"]["metadata"]["labels"]
    if any(labels.get(k) != v for k, v in sel.items()):
        errors.append(f"Deployment/{name}: selector {sel} tidak cocok label {labels}")
    pod = spec["template"]["spec"]
    vols = {v["name"]: v for v in pod.get("volumes", [])}
    for v in vols.values():
        if "persistentVolumeClaim" in v and v["persistentVolumeClaim"]["claimName"] not in pvcs:
            errors.append(f"Deployment/{name}: PVC {v['persistentVolumeClaim']['claimName']} tidak didefinisikan")
        if "configMap" in v and v["configMap"]["name"] not in cms:
            errors.append(f"Deployment/{name}: ConfigMap {v['configMap']['name']} tidak didefinisikan")
        for src in v.get("projected", {}).get("sources", []):
            ref = src.get("configMap") or src.get("secret")
            pool = cms if "configMap" in src else secrets
            if ref["name"] not in pool:
                errors.append(f"Deployment/{name}: sumber projected {ref['name']} tidak didefinisikan")
            for it in ref.get("items", []):
                if it["key"] not in keys(pool.get(ref["name"], {})):
                    errors.append(f"Deployment/{name}: key {it['key']} tidak ada di {ref['name']}")
    for c in pod["containers"]:
        ports = {p.get("name") for p in c.get("ports", [])}
        img = c["image"]
        pol = c.get("imagePullPolicy")
        if img.startswith("supermart-") and pol != "Never":
            errors.append(f"{name}: image lokal {img} harus imagePullPolicy Never")
        if pol is None:
            warns.append(f"{name}: imagePullPolicy tidak eksplisit")
        for vm in c.get("volumeMounts", []):
            if vm["name"] not in vols:
                errors.append(f"{name}: volumeMount {vm['name']} tanpa volume")
        for e in c.get("env", []):
            vf = e.get("valueFrom", {})
            for kind, pool in (("configMapKeyRef", cms), ("secretKeyRef", secrets)):
                if kind in vf:
                    ref = vf[kind]
                    if ref["name"] not in pool or ref["key"] not in keys(pool[ref["name"]]):
                        errors.append(f"{name}: {kind} {ref['name']}/{ref['key']} tidak ditemukan")
        for ef in c.get("envFrom", []):
            if "configMapRef" in ef and ef["configMapRef"]["name"] not in cms:
                errors.append(f"{name}: envFrom ConfigMap {ef['configMapRef']['name']} tidak ada")
        for probe in ("readinessProbe", "livenessProbe", "startupProbe"):
            p = c.get(probe, {})
            for h in ("httpGet", "tcpSocket"):
                port = p.get(h, {}).get("port")
                if isinstance(port, str) and port not in ports:
                    errors.append(f"{name}: {probe} memakai port bernama '{port}' yang tidak ada")
        if not c.get("readinessProbe") or not c.get("livenessProbe"):
            errors.append(f"{name}: readiness/liveness probe belum lengkap")

for name, s in svcs.items():
    t = s["spec"].get("type", "ClusterIP")
    if t != "ClusterIP":
        errors.append(f"Service/{name}: tipe {t} (harus ClusterIP)")
    sel = s["spec"]["selector"]
    targets = [d for d in deps.values()
               if all(d["spec"]["template"]["metadata"]["labels"].get(k) == v for k, v in sel.items())]
    if not targets:
        errors.append(f"Service/{name}: selector {sel} tidak memilih Deployment mana pun")
    for p in s["spec"]["ports"]:
        tp = p.get("targetPort")
        if isinstance(tp, str):
            for d in targets:
                names = {cp.get("name") for c in d["spec"]["template"]["spec"]["containers"] for cp in c.get("ports", [])}
                if tp not in names:
                    errors.append(f"Service/{name}: targetPort '{tp}' tidak ada di {d['metadata']['name']}")

for name, ing in by_kind.get("Ingress", {}).items():
    for r in ing["spec"]["rules"]:
        for p in r["http"]["paths"]:
            svc = p["backend"]["service"]
            if svc["name"] not in svcs:
                errors.append(f"Ingress/{name}: Service {svc['name']} tidak ada")
            elif svc["port"]["number"] not in [x["port"] for x in svcs[svc["name"]]["spec"]["ports"]]:
                errors.append(f"Ingress/{name}: port {svc['port']['number']} tidak diekspos {svc['name']}")

print(f"Berkas diperiksa : {len(set(fn for fn, _ in objs))}")
print(f"Objek ditemukan  : {len(objs)}")
for kind in sorted(by_kind):
    print(f"  {kind:<22} {len(by_kind[kind]):>2}  {', '.join(sorted(by_kind[kind]))}")
for w in warns:
    print("PERINGATAN:", w)
for e in errors:
    print("GALAT:", e)
print("HASIL:", "LULUS" if not errors else f"GAGAL ({len(errors)} galat)")
sys.exit(1 if errors else 0)
