import json, os, sys, urllib.parse, urllib.request, time
OUT = sys.argv[1]; os.makedirs(OUT, exist_ok=True)
API = "https://datasets-server.huggingface.co"
def get(url, tries=4):
    for i in range(tries):
        try: return urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "imgsearch-eval/1.0"}), timeout=60).read()
        except Exception as e:
            time.sleep(3 * (i + 1)); err = e
    raise err
def names(dataset, split, col):
    d = json.loads(get(f"{API}/rows?dataset={dataset}&config=default&split={split}&offset=0&length=1"))
    return next(f["type"]["names"] for f in d["features"] if f["name"] == col)
def rows(dataset, split, col, label_id, n):
    q = urllib.parse.urlencode({"dataset": dataset, "config": "default", "split": split, "where": f'"{col}"={label_id}', "offset": 0, "length": n})
    return [r["row"] for r in json.loads(get(f"{API}/filter?{q}"))["rows"]]
def save(group, sub, row, i):
    p = f"{OUT}/{group}__{sub}__{i}.jpg"
    if not os.path.exists(p):
        open(p, "wb").write(get(row["image"]["src"]))
    return p
CATS = {"abyssinian","bengal","birman","bombay","british_shorthair","egyptian_mau","maine_coon","persian","ragdoll","russian_blue","siamese","sphynx"}
# pets
pn = names("timm/oxford-iiit-pet", "test", "label")
cats = [i for i, n in enumerate(pn) if n in CATS][:8]; dogs = [i for i, n in enumerate(pn) if n not in CATS][:8]
for group, ids in (("cat", cats), ("dog", dogs)):
    for lid in ids:
        for i, r in enumerate(rows("timm/oxford-iiit-pet", "test", "label", lid, 3), 1): save(group, pn[lid], r, i)
    print(group, "done", flush=True)
# food
fn = names("ethz/food101", "validation", "label")
for cls, group in (("pizza","pizza"),("hamburger","hamburger"),("sushi","sushi"),("ice_cream","icecream"),("french_fries","fries"),("donuts","donut")):
    for i, r in enumerate(rows("ethz/food101", "validation", "label", fn.index(cls), 8), 1): save(group, cls, r, i)
    print(group, "done", flush=True)
# cars (varied models)
cn = names("tanganke/stanford_cars", "test", "label")
for lid in range(5, 196, 19)[:10]:
    for i, r in enumerate(rows("tanganke/stanford_cars", "test", "label", lid, 3), 1): save("car", cn[lid].replace(" ", "_")[:30], r, i)
print("car done", flush=True)
# flowers
fl = names("dpdl-benchmark/oxford_flowers102", "test", "label")
for cls in ("rose", "sunflower", "hibiscus", "water lily"):
    if cls in fl:
        for i, r in enumerate(rows("dpdl-benchmark/oxford_flowers102", "test", "label", fl.index(cls), 8), 1): save("flower", cls.replace(" ", "_"), r, i)
print("flower done", flush=True)
