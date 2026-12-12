"""Audit only the immutable synthetic exports, never invoke the prototype."""
import argparse
import os
from pathlib import Path
import subprocess
import sys
from copy import deepcopy

repo = Path(__file__).resolve().parents[1]
args = argparse.ArgumentParser()
args.add_argument("corpus", type=Path)
args.add_argument("--write", action="store_true", help="refresh the Markdown evidence")
opt = args.parse_args()
root = opt.corpus.resolve()
v2 = root / "contratto-v2"
sys.dont_write_bytecode = True
sys.path.insert(0, str(v2))
from comune import H, read, require
from jsonschema import Draft202012Validator

pins = read(v2 / "impronte.json")
require(len(pins) == 51, "manifest count")
for name, pin in pins.items():
    require(H(read(v2 / name)) == pin, name)
print("H Python 51/51", flush=True)
for version in ("contratto", "contratto-v2"):
    subprocess.run([sys.executable, "-B", "-X", "utf8", root / version / "valida.py"], check=True)

env = dict(os.environ, GOPROXY="off", GOTOOLCHAIN="local")
go = subprocess.run(["go", "test", "-count=1", "-v", "-run", "^TestSchema(Corpus|Projection)$",
                     "-args", "-schema-corpus", str(root)], cwd=repo, env=env,
                    stdout=subprocess.PIPE, text=True, encoding="utf-8")
if go.returncode:
    print(go.stdout)
    go.check_returncode()
actual = {}
for line in go.stdout.splitlines():
    if " VECTOR " in line:
        name, result, projection = line.split(" VECTOR ")[1].split()
        actual[name] = result, projection

report = ["# Matrice SCHEMA · giro 25 f286425", "",
          "Prima del confronto Python e Go verificano le 51 H v2. "
          "I validatori Python controllano anche cataloghi, schemi, decisioni, motivi e lotti. "
          "Go confronta H del JSON intero per ogni riga, senza rinominare ID. "
          "Per gli input API il gestore Go serializza la dichiarazione originale su un supporto di test. "
          "Il doppio locale di Onboarding espande il documento, confronta l’intera proiezione e usa la versione del vettore. "
          "Gli stati elencati competono ai consumatori.", "",
          "## Riferimento Python", "",
          "|Caso|Atteso Python|Osservato Go|Scarto sul tratto 39|",
          "|---|---|---|---|"]
ext = ["", "## Esempi contrattuali ed estensioni OUF", "",
       "Il motivo atteso è verificato dai validatori Python. H JSON indica parità di contenuto, "
       "senza attribuire al mock il giudizio dei proprietari. H fonte riguarda il materiale già proiettato. "
       "Le estensioni su liste e decimali, intento e lotti sono distinte dalle attese del prototipo.", "",
       "|Esempio|Atteso Python|Osservato Go|Scarto sul tratto 39|", "|---|---|---|---|"]
for ver, folder, count in (("v1", "contratto", 8), ("v2", "contratto-v2", 10)):
    base = root / folder
    reasons = read(base / "esempi/motivi.json")
    cases = sorted((base / "casi-riferimento").glob("*.json"))
    require(len(cases) == count, "case count")
    for path in cases + sorted((base / "esempi").glob("*.json")) + sorted(base.glob("*.json")):
        name = path.relative_to(root).as_posix()
        data = read(path)
        got, observed = actual[name]
        require(got == H(data), name)
        label = f"{ver} / {path.stem}"
        if path in cases:
            src = data["model"]["source"]
            state = data["model"]["result"]["status"]
            if src["mode"] == "SCHEMA":
                require(observed == src["schemaHash"], name)
                report.append(f"|{label}|{state} · {src['schemaHash']}|{observed}|0 su projection e H · stato → 31–33|")
            else:
                report.append(f"|{label}|{state} · CSV|H JSON identica|0 su H · file e decisioni → 31–33, grafo → 34–35|")
            continue
        if path.name in reasons:
            why = reasons[path.name]
            expected = "rifiuto " + (why.get("error") or why.get("code") or why["keyword"])
            if "reason" in why:
                expected += " · " + why["reason"]
        elif path.name.startswith("lotto-"):
            expected = "chiave duplicata, base conservata" if "duplicato" in name else "originale conservato e B risolto"
        elif path.stem == "intento":
            expected = "H alternativa e richiesta"
        else:
            expected = "valido"
        check = "H JSON identica"
        src = data.get("source", {})
        if observed != "-":
            calculated = H({k: src[k] for k in ("schemaVersion", "projection")})
            require(observed == calculated, name)
            check += " · H fonte " + ("coerente" if observed == src["schemaHash"] else "discordante")
        owner = "34–35 per lotti ed esiti" if path.stem.startswith(("lotto-", "esito", "no-lotto", "no-falso", "no-originale", "no-distribuzione", "no-incompleto")) else "31–33 per modello, piano e intento"
        ext.append(f"|{label}|{expected}|{check}|0 su H · → {owner}|")

def native(body):
    types = dict(string="STRING", integer="LONG", date="DATE", datetime="DATETIME")
    columns = [dict(ordinal=i, name=f["name"], nativeType=f["type"], dataType=types[f["type"]],
                    nullable=f["nullable"], role="ATTRIBUTE") for i, f in enumerate(body["fields"])]
    api = {k: body[k] for k in ("collection", "schemaVersion", "fieldsSha256")}
    api.update(deltaMode="CURSOR", pageSize=1)
    return H(dict(unitKind="COLLECTION", recordModel="ONE_ITEM_ONE_SOURCE_OBJECT", columns=columns,
                  keysDeclared=[body["key"]], geometry=body["geometry"], readParameters=dict(api=api)))

# Independent resolution only for our fixed wire pair, without URI loaders.
def resolved(raw):
    p = deepcopy(raw)
    doc = p["document"]
    defs = doc.pop("$defs")
    require(doc["properties"]["tipo"]["$ref"] == "#/$defs/Categoria", "local ref")
    doc["properties"]["tipo"] = defs["Categoria"] | {"description": doc["properties"]["tipo"]["description"]}
    for node in [doc, *doc["properties"].values()]:
        node["nullable"] = isinstance(node["type"], list)
        if node["nullable"]:
            require(node["type"] == ["string", "null"], "nullable type")
            node["type"] = "string"
        bounds = {k: node.pop(k) for k in ("minimum", "maximum", "minLength") if k in node}
        if bounds:
            node["constraints"] = bounds
    return p

report += ext + ["", "## Coppia HTTP per 32 e 36", "",
                 "Pin nativo simulato con CURSOR, pageSize 1, colonne ordinali da zero. "
                 "H della proiezione calcolata dopo espansione. Nessuna firma o ricevuta reale.", "",
                 "|Profilo|fieldsSha256|Pin nativo|H Python = Go|", "|---|---|---|---|"]
patch = read(repo / "docs/schema-profile.patch.json")
wire_schema = patch["components"]["schemas"]["CollectionSchema"]["properties"]["projection"]
Draft202012Validator.check_schema(wire_schema)
pair = []
for name in ("v5", "v5-description"):
    body = read(repo / "examples" / f"schema-{name}.json")
    Draft202012Validator(wire_schema).validate(body["projection"])
    Draft202012Validator.check_schema(body["projection"]["document"])
    pin = native(body)
    projected = H(dict(schemaVersion=body["schemaVersion"], projection=resolved(body["projection"])))
    fields = H(body["fields"]).removeprefix("sha256:")
    require(actual[name] == (projected, fields) and body["fieldsSha256"] == fields, name)
    pair.append((pin, projected))
    report.append(f"|{name}|{fields}|{pin}|{projected}|")
require(pair[0][0] == pair[1][0] and pair[0][1] != pair[1][1], "description")
result = "\n".join(report) + "\n"
dest = repo / "docs/schema-matrix.md"
if opt.write:
    dest.write_text(result, encoding="utf-8", newline="\n")
require(result == dest.read_text("utf-8"), "matrix drift")
print("OK Go/Python 8+10, esempi, intento, lotti e coppia SCHEMA")
