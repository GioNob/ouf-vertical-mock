# Contratto HTTP `ouf.vertical-mock.v1`

Implementa `ouf.vertical-source.v1` e le garanzie G1–G10 della revisione 4 di `ouf.delta-position.v1`. Le iniezioni di conflitto permettono di riprodurre intenzionalmente una violazione di G2.

## 1. Ruolo e perimetro
Il mock è un servizio HTTP **generico**. Genera a cicli le istanze di un dominio dichiarato in un file (§5) e le espone come un verticale reale.

Ha tre superfici:
- **lettura**, per il consumatore ouf (l'Ingestion, attraverso il Gateway);
- **amministrazione**, per il banco di prova delle linee V4 e V5. ouf non la usa mai;
- **sonde**, per la piattaforma.

Nel repository e nell'immagine non ci sono dati reali, indirizzi, domini o account (D-058). Gli esempi usano dati fittizi e segnaposto.

## 2. Autenticazione
- Ci sono due bearer distinti, letti da file all'avvio: uno di **lettura** e uno di **amministrazione**. Il confronto avviene a tempo costante. Due file con lo stesso valore impediscono l'avvio.
- Le risorse di lettura accettano solo il bearer di lettura, quelle di amministrazione solo il bearer di amministrazione.
- Senza credenziale valida la risposta è `401 {"code":"UNAUTHENTICATED"}`, con `WWW-Authenticate: Bearer`, senza `schemaVersion` e senza altri dati.
- Le sonde (§7) sono anonime.

## 3. Regole comuni delle risposte
- JSON UTF-8. Le date sono RFC 3339 in UTC con `Z`, con la frazione di secondo solo se serve.
- **Versione di schema in ogni risposta autenticata (D-076)**, compresi gli errori `400`, `404`, `409`, `410`, `429` e `503`:
  - nell'intestazione `X-Schema-Version`;
  - nel corpo, nel campo `schemaVersion`.
- **Quale versione:**
  - per le risorse di una collezione, la versione **corrente** della collezione al momento della risposta;
  - per il catalogo e per i comandi globali, il **digest del catalogo**: SHA-256 del JSON canonico dell'elenco `[[collection, schemaVersion], …]` ordinato per `collection`.
- **Errori.** `{"code","message","collection"?,"schemaVersion","epoch"}`. `message` è un testo fisso in inglese, senza dati. Per `410 CURSOR_EXPIRED` la risposta aggiunge `reason` e `sourceCode: "SOURCE_CURSOR_EXPIRED"` (§4.3).
- **JSON canonico:** RFC 8785 (JCS). Vale per tutte le impronte di questo contratto. Il vettore di controllo del task-04 resta valido (§4.2).

## 4. Risorse di lettura

### 4.1 `GET /collections`
```json
{"schemaVersion": "<digest del catalogo>", "epoch": "<32 cifre esadecimali>",
 "collections": [{
   "collection": "edicole", "title": "Edicole (dati fittizi)", "epoch": "<stessa epoca>",
   "schemaVersion": "<64 esadecimali>", "fieldsSha256": "<64 esadecimali>",
   "deltaModes": ["CURSOR", "WATERMARK", "SNAPSHOT"], "defaultMode": "CURSOR",
   "deletions": "EXPLICIT",
   "maxLateness": "PT10M", "retention": "P7D", "retainedFrom": "2026-11-17T22:00:00Z",
   "cycle": "PT1M"}]}
```
- `epoch` identifica la storia del journal con 16 byte casuali in esadecimale. Tutte le collezioni condividono l’epoca del catalogo. Il riavvio la conserva e `reset` ne crea una nuova. Per edicole e cantieri `id` e `revision` possono ripetersi fra epoche. Le collezioni con ciclo di vita seguono la regola di identità del §5.1.
- `deletions`:
  - `EXPLICIT`: le cancellazioni sono eventi `DELETE` nei delta e compaiono nello snapshot finché conservate (§4.3);
  - `SNAPSHOT_ABSENCE`: nessun `DELETE` nelle modalità a delta; un oggetto cancellato sparisce solo dagli snapshot. In questo caso `SNAPSHOT` deve essere fra le `deltaModes`.
- `maxLateness`: il ritardo massimo dichiarato fra `changedAt` e la visibilità di un evento (G6).
- `retainedFrom`: il limite della compattazione. Una posizione è completa solo se non è anteriore a questo istante (G7).

### 4.2 `GET /collections/{c}/schema`
```json
{"collection": "edicole", "epoch": "…", "schemaVersion": "…", "fieldsSha256": "…",
 "fields": [{"name": "cap", "type": "string", "nullable": false, "description": "Codice di avviamento postale"}],
 "key": ["id"],
 "geometry": {"field": "geometria", "type": "Point", "crs": "EPSG:4326"}}
```
- **`type`** è un tipo base del vocabolario `ouf.value-types.v1` ammesso dal contratto della fonte: `string`, `integer`, `decimal`, `boolean`, `date`, `datetime` oppure `geometry`. `geometry` è un GeoJSON.
- **`fieldsSha256`** è lo SHA-256, in 64 cifre esadecimali minuscole, del JSON canonico dell'array `fields`:
  - l'array è ordinato per `name`;
  - ogni elemento ha esattamente le quattro chiavi `description`, `name`, `nullable` e `type`.

  Vettore di controllo: `[{"description":"Caffè","name":"id","nullable":false,"type":"string"}]` → `9d6a480a969b79b83dc6398f197b32c3c9dffa10e8cdd82dd34fa250fa632610`.
- **`schemaVersion`** è lo SHA-256 del JSON canonico di `[fields ordinati, key, geometry]`. È opaco e deterministico:
  - lo stesso schema ha sempre la stessa versione, anche dopo un ritorno a uno schema precedente;
  - qualsiasi differenza di nome, tipo, nullabilità, descrizione, chiave o geometria cambia la versione.
- Per le collezioni con ciclo di vita, `schemaVersion` include anche la dichiarazione `lifecycle` (§5.1). Catalogo e schema espongono `stateField` e `states`. `fieldsSha256` continua a coprire i soli campi.
- **Chiave:** in v1 è sempre `["id"]`, una stringa non vuota e stabile per oggetto.

### 4.3 `GET /collections/{c}/items`
**Parametri:**
- `mode`: facoltativo, altrimenti vale `defaultMode`. Una modalità che la collezione non offre dà `400 MODE_NOT_OFFERED`;
- `limit`: da 1 a 1000, predefinito 100;
- `CURSOR`: `cursor`, un token opaco. Senza `cursor` la lettura parte dall'inizio della storia conservata. Per il primo caricamento vedi G9 e `ouf.delta-position.v1` §5;
- `WATERMARK`: la prima pagina usa `changedSince`, una data RFC 3339, e `afterId`, facoltativo. Le pagine successive usano `cursor`;
- `SNAPSHOT`: `page`, un token opaco;
- `fields`: proiezione facoltativa delle proprietà in tutte le modalità, per esempio `fields=cap,indirizzo` per `edicole`;
- `status`: filtro facoltativo sui codici di stato nativi, disponibile per le collezioni con ciclo di vita (§5.1).

Parametri incoerenti con la modalità danno `400 INVALID_POSITION`.

**Proiezione dei campi.** `fields` è una lista di nomi esatti dello schema corrente della collezione, separati da virgola, senza spazi. L'ordine e i duplicati nella lista sono irrilevanti. Un nome vuoto o sconosciuto dà `400 INVALID_FIELDS`. `schemaVersion` e `fieldsSha256` identificano sempre lo schema completo.

La selezione contribuisce a `snapshotId` ed è vincolata ai token firmati `page`, `next` e `resume.cursor`. Nelle continuazioni, omettere `fields` conserva la selezione del token. Se si specifica un insieme valido diverso, la risposta è `400 INVALID_POSITION`. Vale anche per un token emesso senza proiezione. La lista è verificata contro lo schema corrente a ogni richiesta, anche quando viene ereditata. Se un campo selezionato viene rimosso o rinominato, la lettura restituisce `400 INVALID_FIELDS`.

`resume.watermark` include `fields` quando lo snapshot usa una proiezione. La prima richiesta `WATERMARK` e i poll successivi sono nuove letture basate su `changedSince` e `afterId`, che da soli indicano solo un punto temporale. Per mantenere la proiezione, il consumatore invia `fields` con ogni nuovo poll. Durante la paginazione `WATERMARK` la selezione è vincolata al `cursor` come nelle altre modalità.

**Busta:**
```json
{"collection": "edicole", "schemaVersion": "…", "fieldsSha256": "…", "epoch": "<epoca corrente>", "mode": "CURSOR",
 "items": [
   {"id": "E-000042", "revision": 7, "op": "UPSERT", "changedAt": "2026-11-24T22:15:02Z", "properties": {"id": "E-000042", "…": "…"}},
   {"id": "E-000017", "revision": 4, "op": "DELETE", "changedAt": "2026-11-24T22:15:03Z"}],
 "next": "<opaco>|null", "hasMore": false,
 "snapshotComplete": null, "snapshotId": null, "resume": null,
 "positionExpiresAt": "2026-12-01T22:15:02Z|null"}
```
- **Rappresentazione:**
  - ogni item della risposta è reso con lo schema di `schemaVersion` della busta, anche nella rilettura di una posizione vecchia. Una risposta corrisponde a uno schema;
  - tutti gli item portano i metadati tecnici `id`, `revision`, `op` e `changedAt`;
  - `UPSERT` porta in `properties` solo i campi selezionati. Senza proiezione porta tutti i campi dello schema, compreso `id`. Con una proiezione `properties.id` compare se richiesto. `null` compare solo nei campi `nullable`;
  - `DELETE` contiene i soli metadati tecnici.
- **Ordine nella risposta:** `changedAt`, poi `id`, poi `revision`, poi la sequenza di arrivo.
- **`CURSOR`:**
  - la posizione individua un intervallo della **sequenza di arrivo**;
  - il **primo uso** di una posizione ne fissa in modo durevole il limite superiore. Le riletture dello stesso token restituiscono quindi gli stessi eventi, nello stesso ordine e con le stesse pagine, finché la posizione è conservata (G4);
  - sull'ultima pagina `hasMore=false` e `next` è la posizione da cui parte il poll successivo. Non è mai `null`.
- **`WATERMARK`:**
  - restituisce gli eventi visibili con la coppia (`changedAt`, `id`) strettamente maggiore di (`changedSince`, `afterId`);
  - senza `afterId` comprende tutti gli `id` all'istante indicato;
  - sull'ultima pagina `next=null`. Il consumatore costruisce il poll successivo da solo, con il ritardo di sicurezza (`ouf.delta-position.v1` §4.2).
- **`SNAPSHOT`:**
  - la prima pagina fissa il taglio della sequenza di arrivo. Per ogni oggetto vivo compare un `UPSERT` con la massima revisione visibile al taglio. Con `EXPLICIT` compare anche ogni oggetto cancellato il cui `DELETE` è ancora conservato al taglio. L’item contiene solo `id`, `revision`, `op: "DELETE"` e `changedAt` della cancellazione e segue lo stesso ordinamento degli `UPSERT`. Con `SNAPSHOT_ABSENCE` gli oggetti cancellati restano assenti;
  - tutte le pagine riportano lo stesso `snapshotId` e lo stesso `snapshotAt`, uguale a `resume.snapshotAt` sull’ultima. Solo l'ultima ha `snapshotComplete=true`, le altre `false`;
  - l'ultima pagina porta `resume`, con un campo per ogni modalità a delta offerta. Esempio: `{"cursor":"…","watermark":{"changedSince":"…"},"snapshotAt":"…"}` (G9). Il punto dello snapshot è l'istante `snapshotAt` del mock in cui la prima pagina ha fissato il limite della sequenza;
    - **`cursor`** riparte **esattamente** dal punto dello snapshot: contiene tutti e soli gli arrivi successivi;
    - **`watermark`** è una ripresa **sicura, non esatta**: `changedSince = snapshotAt − maxLateness`, senza `afterId`. Per G6, ogni evento non ancora visibile al punto dello snapshot ha `changedAt` successivo a quell'istante. La risposta può ripetere eventi già coperti dallo snapshot. Il consumatore li scarta per chiave dell'evento (`ouf.delta-position.v1` §4.2 e §7). Con una soglia temporale una ripresa esatta non è possibile: un evento in ritardo può avere `changedAt` anteriore a eventi già visibili.
- **`positionExpiresAt`:**
  - è l'istante oltre il quale `next`, o `resume`, non sarà più completa: la data di registrazione del primo evento non ancora coperto, più la retention;
  - durante uno snapshot conta anche la scadenza del primo arrivo corrispondente a un `DELETE` ancora da leggere. Una continuazione che lo ha perso dà `410` con `reason: "RETENTION"`;
  - vale `null` se nessun arrivo necessario alla posizione è in scadenza.

**Errori tipizzati:**

| Stato | `code` | Quando |
|---|---|---|
| 400 | `INVALID_LIMIT`, `INVALID_MODE`, `MODE_NOT_OFFERED`, `INVALID_POSITION` | Parametri non validi o token alterato |
| 400 | `INVALID_FIELDS` | Lista di proiezione con un nome vuoto o assente dallo schema corrente della collezione |
| 404 | `UNKNOWN_COLLECTION` | Collezione assente. `schemaVersion` è il digest del catalogo |
| 410 | `CURSOR_EXPIRED` | Il corpo riporta `sourceCode: "SOURCE_CURSOR_EXPIRED"` e `reason`. `EPOCH_CHANGED` indica una posizione firmata di un’epoca precedente e include l’`epoch` corrente. `RETENTION` indica compattazione, anche per `changedSince` anteriore a `retainedFrom` |
| 429 | `RATE_LIMITED` | Limite di letture o guasto simulato; c'è sempre `Retry-After` in secondi interi |
| 503 | `SOURCE_UNAVAILABLE` | Guasto simulato; `Retry-After` se noto |

## 5. Dominio configurabile
Il dominio sta in un file JSON (`OUF_MOCK_DOMAIN_FILE`), con schema `ouf.vertical-mock-domain.v1`. Il repository fornisce `examples/domain-lab.json` con due collezioni fittizie:
- `edicole`: punto, indirizzo, CAP, località, tipologia, servizi, telefono dimostrativo, data di apertura;
- `cantieri`: poligono, intervento, data di inizio e data di fine.

```json
{"schema": "ouf.vertical-mock-domain.v1",
 "collections": [{
   "collection": "edicole", "title": "Edicole (dati fittizi)", "idPrefix": "E-",
   "delta": {"modes": ["CURSOR", "WATERMARK", "SNAPSHOT"], "defaultMode": "CURSOR", "deletions": "EXPLICIT"},
   "generation": {"count": 5, "create": 50, "update": 40, "delete": 10, "duplicate": 0, "late": 0, "maxLateness": "PT10M"},
   "geometry": {"field": "geometria", "type": "Point", "crs": "EPSG:4326", "bbox": [12.0, 45.0, 12.09, 45.09]},
   "fields": [
     {"name": "id", "type": "string", "nullable": false, "description": "Identificativo naturale", "generator": {"kind": "id"}},
     {"name": "indirizzo", "type": "string", "nullable": false, "description": "Via e numero civico",
      "generator": {"kind": "template", "pattern": "{choice:Via delle Lanterne|Via dei Gelsi} {int:1..120}", "varies": "OBJECT"}},
     {"name": "geometria", "type": "geometry", "nullable": false, "description": "Posizione", "generator": {"kind": "point"}}]}]}
```

**Regole del file:**
- `collection` segue `^[a-z][a-z0-9_-]{0,62}$`. I nomi dei campi seguono `^[A-Za-z_][A-Za-z0-9_]{0,63}$`. `id` è obbligatorio e usa il generatore `id`.
- `delta.modes` non è vuoto e `defaultMode` vi appartiene. `SNAPSHOT_ABSENCE` richiede `SNAPSHOT`.
- `generation`:
  - `create`, `update` e `delete` sono pesi percentuali interi con somma 100;
  - `duplicate` e `late` sono percentuali da 0 a 100 delle operazioni del ciclo;
  - `maxLateness` non supera `OUF_MOCK_MAX_LATENESS`.
- **Generatori**, elenco chiuso:
  - `id`;
  - `choice` con `values`;
  - `template` con segnaposto `{choice:a|b}` e `{int:min..max}`;
  - `integer` con `min` e `max`;
  - `decimal` con `min`, `max` e `scale`;
  - `boolean`;
  - `date` con `from` e `to`, oppure `after` (un altro campo data) con `minDays` e `maxDays`;
  - `datetime` con `source` uguale a `CHANGED_AT` oppure `RANGE`;
  - `point` e `polygon`, entro `geometry.bbox`;
  - `lifecycle` per i campi di stato, presentazione e conclusione del §5.1.

  `varies` vale `OBJECT` (stabile per oggetto) oppure `REVISION` (cambia a ogni revisione). `nullPercent` è ammesso solo sui campi `nullable`.
- **Valori deterministici:** ogni valore deriva da seme, collezione, `id`, campo d'origine e, con `REVISION`, dalla revisione. Lo stesso seme con gli stessi comandi ripete gli stessi oggetti.
- **Errori:** un file non valido impedisce l'avvio con un messaggio che indica campo e regola.
- **Rapporto con il journal:** il file **inizializza** un journal nuovo. Dopo, l'autorità è il journal. Se il file cambia:
  - `/admin/status` lo segnala con due impronte diverse;
  - per applicarlo serve `POST /admin/reset {"reloadDomain": true}`.

### 5.1 Profilo SUAP

[Il dominio fittizio SUAP](../examples/domain-suap.json) usa due collezioni, una per tipo di procedimento. La busta identifica il tipo in `collection` e lo schema applicabile in `schemaVersion`. L'`id` identifica la singola istanza nel tipo. `properties` contiene i riferimenti e i valori del procedimento con i nomi del gestionale. L'associazione con eventuali oggetti urbani compete a OUF.

| Collezione | Campo di stato | Stati nativi (presentata, conclusa, riaperta) | Data di presentazione | Data di conclusione |
|---|---|---|---|---|
| `scia_vicinato` | `stato_pratica` | `RICEVUTA`, `EVASA`, `RIESAME` | `data_invio_scia` | `data_chiusura_scia` |
| `aut_carburanti` | `esito_iter` | `ISTR`, `DEFIN`, `RIATT` | `data_domanda` | `data_definizione` |

- In `GET /collections` e `GET /collections/{c}/schema`, `stateField` indica il campo in `properties` e `states` elenca i codici disponibili. La scelta degli stati da acquisire spetta al consumatore.
- In `GET /collections/{c}/items?mode=SNAPSHOT&status=EVASA` si selezionano le SCIA concluse al taglio dello snapshot. `status` accetta uno o più codici nativi separati da virgola. Codici sconosciuti o un filtro su una collezione priva di stati danno `400 INVALID_POSITION`. Per leggere tutti gli stati si omette il filtro all'inizio.
- Il delta filtrato include gli eventi che hanno uno stato selezionato prima o dopo la modifica. Una riapertura arriva quindi come `UPSERT` anche nel delta delle sole concluse. Se lo stato rientra in `fields`, o la lettura è senza proiezione, l'item riporta il nuovo stato. Il `DELETE` di una pratica nel perimetro compare nel delta e nello snapshot finché conservato. Il filtro si conserva in `page`, `resume.cursor` e `next`. Nelle richieste successive si può ometterlo o ripetere lo stesso insieme di stati.
- `close` conclude una pratica presentata o riaperta. `update` produce una rettifica mantenendo stato e date amministrative, anche dopo la conclusione. `reopen` riapre una pratica conclusa e azzera la data di conclusione. Queste modifiche avanzano `revision` e `changedAt` sullo stesso `id`. Le date amministrative sono date civili UTC e la data di conclusione vale `null` finché la pratica è aperta. Una nuova chiusura imposta la data della nuova conclusione.
- La dichiarazione facoltativa `lifecycle` associa `stateField`, `presentedField` e `closedField` a tre campi distinti con generatore `lifecycle`, rispettivamente `string` obbligatorio, `date` obbligatoria e `date` nullable. `initial`, `closed` e `reopened` dichiarano tre codici distinti. Il generatore automatico usa una parte delle operazioni `update` per chiudere o riaprire l'istanza estratta, secondo il suo stato corrente.
- Il journal riserva gli identificativi già usati per ogni tipo anche dopo cancellazione, compattazione, riavvio e `reset`. Una creazione con un `id` già usato restituisce `409 TARGET_NOT_AVAILABLE`. La garanzia vale nella stessa directory dati con il relativo journal.

### 5.2 Scenario V5 a due fonti

`seed-v5 <new-directory> <seed>` prepara offline i journal `suap/` e `tributi/` e scrive `expected-v5.json` nella directory padre, che non deve esistere. Dalla radice del repository il comando usa i due domini di esempio senza cambiare il profilo SUAP. Avviare le istanze su porte distinte (per esempio `8081` e `8082`), ciascuna con il proprio journal come `OUF_MOCK_DATA_DIR` e con il proprio `OUF_MOCK_DOMAIN_FILE` (`examples/domain-suap.json` e `examples/domain-tributi.json`). Usare il formato journal ordinario, con `OUF_MOCK_V3_FIXTURES=disabled`. Vedere i [comandi di avvio](../README.md#demo-v5-suap-e-tributi).

- Lo snapshot di `scia_vicinato` contiene quattro pratiche `EVASA`; quello di `utenze_tari` contiene quattro posizioni. I riferimenti nativi condivisi sono foglio e particella/mappale, indirizzo e, dove concorde, P.IVA. Gli identificativi `SCIA-FITT-*` e `TARI-FITT-*` sono locali, non sono chiavi di correlazione. La collezione `aut_carburanti` resta vuota nello scenario.
- `expected-v5.json` contiene `seed` (intero con segno a 64 bit) e `cases`. Ogni caso riporta `case`, `suapId`, `tributiIds`, `foglio` e `particella`. `solo_suap` non ha controparti, `concorde` ne ha una con la stessa P.IVA, `discordante` ne ha una con P.IVA diversa, `ambiguo` ne ha due con la stessa coppia catastale, lo stesso indirizzo e la stessa P.IVA. Il file è l'oracolo per il banco, non una risposta HTTP.
- Nei payload di lettura non compaiono etichette dei casi, corrispondenze tra ID né identificativi OUF. Il registro amministrativo (§6.2) espone solo eventi e stato della singola fonte. Interpretare le evidenze, risolvere i fili aperti e unire i dati spetta al consumatore.
- Nei journal iniziali la generazione periodica è ferma. Ripetere il comando su una directory nuova con lo stesso seme riproduce riferimenti, corrispondenze e valori sintetici iniziali, non timestamp, epoche o cursori. `reset` non rigenera lo scenario. Restano applicabili la retention ordinaria al delta e i normali comandi amministrativi.

## 6. Amministrazione (solo banco di prova)
Tutte le risposte portano `schemaVersion` (§3). Ogni comando che produce eventi restituisce anche:
- le righe del registro atteso (§6.2) generate dal comando;
- `nextSince`.

I comandi sono atomici. Un lotto che non si può eseguire per intero fallisce con `409 TARGET_NOT_AVAILABLE` e non scrive nulla.

### 6.1 Comandi
| Comando | Corpo | Effetto |
|---|---|---|
| `POST /admin/rate` | `{"collection"?, "count"?, "create"?, "update"?, "delete"?, "duplicate"?, "late"?, "maxLateness"?, "cycle"?}` | Modifica parziale della generazione di una collezione, o di tutte. `cycle` è globale, da `PT1S` in su |
| `POST /admin/inject` | `{"collection", "kind", "id"?, "count"?, "lateness"?, "revision"?, "properties"?}` | `create`, `update`, `delete`, `duplicate`, `late`, `tombstone`, `conflict`, `hide`, `show`, `close` e `reopen`. Le opzioni sono descritte sotto. |
| `POST /admin/schema` | `{"collection", "action", "name"?, "newName"?, "type"?, "nullable"?, "description"?, "generator"?, "version"?}` | `action` vale `add`, `remove`, `rename`, `type`, `nullable`, `describe` oppure `revert`, che richiede una `version` già vista nella collezione. Vale **subito**, per le risposte e per gli eventi nuovi. Restituisce `previousSchemaVersion`, `schemaVersion` e `fieldsSha256` |
| `POST /admin/outage` | `{"collection"?, "kind": "UNAVAILABLE\|RATE_LIMITED", "duration", "retryAfter"?}` | Guasto simulato sulle sole risorse di lettura. `duration` uguale a `PT0S` chiude subito. La generazione continua |
| `POST /admin/clock` | `{"advance": "PT6H"}` | Sposta in avanti l'orologio del mock, mai indietro. Serve a provare retention e ritardi senza attese. Disponibile solo con `OUF_MOCK_CLOCK_CONTROL=enabled`, altrimenti `404` |
| `POST /admin/reset` | `{"reloadDomain"?: false}` | Nuova epoca: storia vuota, schemi iniziali, posizioni precedenti scadute (`410`) |
| `GET /admin/status` | — | `epoch` corrente, configurazione effettiva, generazione per collezione, eventi in attesa di visibilità, guasto, testa e limite della sequenza, `retainedFrom`, scarto dell'orologio, impronte del file di dominio e del journal |

**Semantica del ritardo** (`late`, sia generato sia iniettato):
- l'evento nasce con `changedAt` nell’orologio della fonte, successivo al `changedAt` della revisione precedente dello stesso oggetto, e resta **in attesa**;
- diventa visibile, cioè riceve la sua sequenza di arrivo, quando scade il ritardo. La pubblicazione avviene al più tardi al primo fra:
  - il ciclo successivo;
  - la prima richiesta autenticata successiva;
  - un `clock`.
- intanto l'oggetto può ricevere altre revisioni, visibili subito. Il consumatore vede allora `r+1` prima di `r`: è il caso «fuori ordine».

  Anche una cancellazione può precedere un aggiornamento in ritardo: il caso «tombstone prima dell'aggiornamento tardivo».

`close` e `reopen` richiedono una collezione con ciclo di vita, un `id` esplicito e `count=1`. Se lo stato corrente impedisce la transizione, il comando restituisce `409 TARGET_NOT_AVAILABLE`.

`revision`, `properties`, `tombstone`, `conflict`, `hide` e `show` richiedono `OUF_MOCK_V3_FIXTURES=enabled` nel mock.

- `revision` è un intero JSON esatto da 1 a 9223372036854775807. Richiede un singolo `id` e `count=1`. Per un nuovo evento deve superare l’ultima revisione assegnata, comprese quelle in attesa. Per `duplicate` e `conflict` seleziona un arrivo conservato entro `maxLateness`. Senza `revision`, i due comandi scelgono la revisione corrente visibile.
- `tombstone` pubblica un `DELETE` per un `id` assente o già cancellato, nelle collezioni `EXPLICIT`. `delete` continua ad agire su un oggetto vivo.
- `conflict` pubblica una copia discordante con gli stessi `id`, `revision` e `changedAt`. Con `properties` modifica la provenienza di un `UPSERT`. Nelle collezioni `EXPLICIT`, senza `properties` inverte l’operazione. La copia entra nel delta e nel registro atteso. Lo stato della fonte conserva la versione originale.
- `hide` e `show` nascondono e ripristinano nello snapshot un `UPSERT` con la stessa revisione. Richiedono un `id` e una collezione `SNAPSHOT_ABSENCE`. Il delta esclude questi comandi e il registro li indica come `SNAPSHOT_ONLY`.
- `properties` accetta `SOURCE_URL` come testo HTTP(S) inerte e `CONSULTED_ON` come data civile. Ogni campo fornito deve esistere nello schema con il tipo corrispondente.

### 6.2 Registro atteso (V5)
**`GET /admin/expected?since=<seq>&limit=<1..5000>&collection=<c>?&renderAs=<schemaVersion>?`** elenca, in ordine di arrivo, gli eventi **visibili** con sequenza maggiore di `since`:
```json
{"schemaVersion": "…", "rows": [{
   "sequence": 123, "epoch": "<epoca corrente>", "recordedAt": "…", "collection": "edicole",
   "origin": "GENERATED|INJECTED", "kind": "CREATE|UPDATE|DELETE|DUPLICATE|LATE_UPDATE|CLOSE|REOPEN|TOMBSTONE|CONFLICT|SNAPSHOT_HIDE|SNAPSHOT_SHOW",
   "lateness": "PT3M|null", "deleteVisibility": "EXPLICIT|SNAPSHOT_ONLY|null",
   "emittedSchemaVersion": "…", "renderedSchemaVersion": "…",
   "item": {"id": "…", "revision": 7, "op": "UPSERT", "changedAt": "…", "properties": {}},
   "contentSha256": "…"}],
 "nextSince": 123, "hasMore": false}
```
- **`renderAs`:**
  - rende ogni item con uno schema già visto nella collezione, per esempio quello approvato in ouf;
  - senza `renderAs` vale lo schema in vigore all'emissione;
  - una versione sconosciuta dà `400 UNKNOWN_SCHEMA_VERSION`.
- Ogni riga riporta l’`epoch` dell’arrivo, anche nelle risposte dei comandi. `contentSha256` coincide con `itemSha256` di `ouf.delta-position.v1` §2.
- **`contentSha256`** è lo SHA-256 del JSON canonico dell'oggetto `item`. Prima della serializzazione RFC 8785, `revision` diventa una stringa con la sua rappresentazione decimale esatta, come `"9007199254740993"`. Sul filo resta un intero JSON. Gli altri campi mantengono i valori ricevuti.
- Gli eventi in attesa non compaiono nel registro e si contano in `/admin/status`.

**`GET /admin/expected/state?collection=<c>&asOf=<sequence>&renderAs=?&after=<id>?&limit=?`** restituisce lo stato subito dopo l’arrivo con sequenza globale `asOf`, incluso. Senza `asOf` usa la testa osservata durante la richiesta. La busta riporta il taglio effettivo `asOf`, `epoch`, `schemaVersion` corrente e `renderedSchemaVersion`. Gli item sono ordinati per `id`.

- oggetti vivi: `id`, `revision`, `changedAt`, `properties`, `contentSha256`;
- oggetti cancellati ancora conservati: `id`, ultima `revision`, `deletedAt`.

Il limite inferiore incluso è `floor` di `/admin/status`. Un taglio precedente dà `410 CURSOR_EXPIRED` con `reason: "RETENTION"`. Un valore negativo, non intero o oltre la testa dà `400 INVALID_POSITION`. Per verificare I3, usare su tutte le pagine lo stesso `asOf`, pari all’ultima sequenza coperta dalla posizione confermata, e la stessa resa `renderAs`.

### 6.3 Driver per le prove V3

Il probe invoca una volta per operazione l’eseguibile indicato in `OUF_CONFORMANCE_DRIVER` e gli passa un oggetto JSON su stdin. Il codice di uscita 0 indica che l’operazione è pronta per essere osservata. Per `prepare`, il codice 77 indica che il driver non fornisce quello scenario. Il risultato di test mostra il caso come saltato. Le opzioni `revision` vanno lette come interi esatti a 64 bit.

```json
{"operation":"inject","arguments":{"collection":"collezione-test","kind":"create","id":"v3-events"}}
```

| Operazione | Azione attesa dal driver |
|---|---|
| `prepare` | `collection` e `scenario` identificano la prova. Predisporre una collezione di laboratorio vuota, senza arrivi automatici, con la stessa capacità annunciata dal catalogo. |
| `inject` | Predisporre l’arrivo con la semantica e gli argomenti del §6.1. La fonte assegna le nuove revisioni e il probe le legge dalle pagine. Le richieste `late` rispettano `maxLateness`. Una prova negativa usa un arrivo `conflict` intenzionale. |
| `schema` | Aggiungere un campo e restaurare la versione indicata con `revert`. Nella prova di interruzione dello snapshot, rendere visibile il cambio di schema sulla pagina di continuazione. |
| `provenance` | Preparare una collezione con `SOURCE_URL` e `CONSULTED_ON`, mantenendo stabili gli altri valori tra gli update della prova. |
| `clock` | Avanzare l’orologio della fixture di `advance` (durata ISO 8601), pubblicando gli arrivi dovuti e applicando la retention. |
| `reset` | Avviare una nuova storia per la collezione, cambiando epoca e rendendo identificabili le vecchie posizioni come scadute per cambio d’epoca. |

Il driver può usare API di laboratorio o altri meccanismi del fornitore. I comandi `/admin/*` sono una possibile implementazione del driver. Le prove usano soltanto l’URL e il bearer di lettura per interrogare la fonte.

## 7. Sonde e processo
- `GET /health/live` restituisce `204`.
- `GET /health/ready` restituisce `204` quando il journal è caricato e scrivibile, altrimenti `503`.
- Le sonde hanno corpo vuoto, sono senza intestazione di schema e non risentono dei guasti simulati: la readiness descrive il processo, non la fonte simulata.
- **Arresto:** su `SIGTERM` l'arresto è ordinato. Il servizio chiude le richieste in corso, sincronizza il journal ed esce con codice 0 entro 10 secondi.
- **Scrittore unico:** un lock esclusivo nella directory dati garantisce un solo processo per directory. Una seconda istanza termina con un errore esplicito.
- **Cancello d'avvio:** il processo può non essere il PID 1. L'immagine permette il cancello d'avvio della pipeline dei moduli (`/bin/sh -c '<gate>' ouf-gated-application <comando>`, `ouf-deploy/tools/module_release/contract.py`).

## 8. Configurazione (D-056)
| Variabile | Predefinito | Note |
|---|---|---|
| `OUF_MOCK_PORT` | `8080` | Porta d'ascolto nel container |
| `OUF_MOCK_DATA_DIR` | obbligatoria | Directory del journal e del lock |
| `OUF_MOCK_DOMAIN_FILE` | obbligatoria | File di dominio (§5). L'immagine contiene l'esempio in `/usr/share/ouf-vertical-mock/examples/domain-lab.json` |
| `OUF_MOCK_READ_TOKEN_FILE`, `OUF_MOCK_ADMIN_TOKEN_FILE` | obbligatorie | File distinti, in sola lettura |
| `OUF_MOCK_SEED` | `1` | Intero a 64 bit |
| `OUF_MOCK_CYCLE` | `PT1M` | Un ciclo al minuto (D-093, punto 11) |
| `OUF_MOCK_RETENTION` | `P7D` | Storia rigiocabile (D-093, punto 11) |
| `OUF_MOCK_MAX_LATENESS` | `PT10M` | Ritardo massimo ammesso; minore della retention |
| `OUF_MOCK_READ_MIN_INTERVAL` | `PT0S` | Intervallo minimo fra letture di una collezione; sotto la soglia risponde `429` |
| `OUF_MOCK_CLOCK_CONTROL` | `disabled` | `enabled` abilita `/admin/clock`, solo in prova |
| `OUF_MOCK_V3_FIXTURES` | `disabled` | `enabled` abilita le fixture V3 con un journal v2 in una directory dati di laboratorio separata |

Le durate sono ISO 8601. Un valore non valido impedisce l'avvio.

## 9. Immagine e artefatto governato
- **Immagine `ouf-vertical-mock`:**
  - runtime `alpine:3.22`, con `/bin/sh` e `sleep` per il cancello;
  - utente `10008:10008`, distinto da quelli degli altri moduli;
  - binario `/usr/local/bin/ouf-vertical-mock`, comando `serve`, `EXPOSE 8080`, `STOPSIGNAL SIGTERM`;
  - nessun `VOLUME`: i mount li dichiara l'installazione.
- **CI `module-ci.yml`**, su `push`, `pull_request` e `workflow_dispatch`, con le convenzioni dei moduli:
  - etichette `org.opencontainers.image.revision` e `org.opencontainers.image.source`;
  - scansione Trivy;
  - prova del cancello;
  - nelle PR, l'artefatto `vertical-mock-governed-image-<runId>` con `image.tar.gz`, `manifest.json` (`ouf.vertical-mock-tested-image.v1`) e `SHA256SUMS`, conservato 14 giorni;
  - i campi del manifest seguono quelli di `ouf.udp-tested-image.v1`, senza le migrazioni Flyway e con `contract: "ouf.vertical-mock.v1"` e `journalFormat: "ouf.vertical-mock-journal.v1"`. `targetApplyAuthorized`, `humanBudgetGranted` e `releaseAcceptance` sono sempre `false`.

## 10. Registro della configurazione (D-065)
| Archivio | Contenuto | Segreti | Cattura e ripristino |
|---|---|---|---|
| Directory dati (`OUF_MOCK_DATA_DIR`) | Journal degli eventi e degli schemi, epoca e chiave HMAC delle posizioni | Sì: la chiave delle posizioni, che non va pubblicata | Dati di prova rigenerabili. Si possono non catturare; il ripristino è un `reset` (invalida le posizioni dei consumatori: `POSITION_LOST` voluto) |
| File dei token | Bearer di lettura e di amministrazione | Sì | Custodia dell'installazione; rotazione con riavvio. Il consumatore ouf riceve il bearer di lettura solo per riferimento (`credentialRef`) |
| File di dominio | Collezioni, campi, generatori | No | Versionato nella configurazione dell'installazione |

## 11. Versioni
- Il contratto si chiama `ouf.vertical-mock.v1`. Le aggiunte compatibili restano v1.
- Il formato predefinito `ouf.vertical-mock-journal.v1` è condiviso con il predecessore. Le fixture V3 usano `ouf.vertical-mock-journal.v2`. All’avvio il mock verifica che il formato del journal corrisponda alla configurazione.
