# SCHEMA sintetico per la linea V

Solo laboratorio isolato. Restano chiuse le aperture V. Prima servono i due CSV, D-119/126 e le verifiche di 37 e 38, incluse R-069, R3, g3/A4 e T2 installata spenta. Nessuna prova qui è un collaudo del sito.

## Profilo per 38

Usare due istanze indipendenti della stessa revisione. Per ciascuna fornire nel profilo una porta, una directory dati nuova, i riferimenti ai due file dei bearer distinti e il percorso del file di dominio. Montare il JSON in sola lettura. L'immagine storica incorpora soltanto il dominio lab. Non usare la directory della demo SUAP/Tributi. Il comando esistente `seed-v5` conserva la demo precedente.

| Dominio v1 | Collezione | Tipo locale | Enum di tipo |
|---|---|---|---|
| [sportelli](../examples/domain-v5-sportelli.json) | sportelli | Sportello | A, B |
| [recapiti](../examples/domain-v5-recapiti.json) | recapiti | Recapito | P, S |

Per entrambe le unità `collection:0` la chiave dichiarata è `/id`. Il codice e il nome possono riferirsi alla sede oppure all'ente. L'enum non attesta un legame PAIR. Chiedere il fatto discriminante o sospendere. Il test di sola descrizione chiarisce il nome della sede. La scelta, la rettifica, il rifiuto della scheda superata e la conferma in una nuova chat competono a 31–33 e THS. Nessun avvio in ATTESA_LOTTO.

| OUF_MOCK_SCHEMA_PROFILE | Risposta |
|---|---|
| `disabled` o assente | Comportamento v1, anche per `fields` e posizioni già esistenti |
| `v5` | Metadati storici più `projection`, ITEMS negato con 403 SCHEMA_ONLY |
| `v5-description` | Come v5, varia solo la descrizione di `nome` nella proiezione. Vettore di confronto, non abilitare sul relativo pin una lettura con profilo diverso |
| `v5-active` | Stesso documento di v5, letture storiche consentite con il bearer di lettura dopo attivazione simulata distinta |

Il profilo è di processo. Usare istanze separate per pratiche storiche. Una query non attiva la proiezione. Profili ignoti e domini fuori elenco impediscono l'avvio. Gli hash in `schema.go` fissano il dominio decodificato comprensivo dei generatori. Il digest dei byte deve anche combaciare con quello del journal. Un cambio di schema o generatore rende indisponibili SCHEMA e ITEMS con 409 SCHEMA_DRIFT prima di consumare la posizione. Il catalogo continua a mostrare la versione nativa. Rimuovere il profilo non è un meccanismo di revoca. Isolare i lettori prima di tornare a v1.

Il mock non chiama IAM o servizi esterni. Host, porte, URL base distinte, reti e percorsi sono dati del profilo di laboratorio. La stringa operation descrive la risorsa relativa della collezione, senza autorità di rete. IAM esterno, issuer, realm, tenant, certificati, capability e firme sono a carico di 36/37. Nessun nuovo diritto, token o dato di installazione nel documento. [Registro D-065](CONFIGURATION_REGISTER.md).

## Vettori per 32 e 36

Applicare la [JSON Merge Patch](schema-profile.patch.json) alla [specifica v1](openapi.json) solo per il profilo sintetico. La specifica v1 resta invariata. I corpi [base](../examples/schema-v5.json) e [sola descrizione](../examples/schema-v5-description.json) sono i byte del gestore Go con epoca sintetica fissa. Verificare che Gateway li inoltri integralmente. Verificare con Onboarding l'unità READY, il pin nativo e H dopo espansione locale, inclusa la descrizione accanto al riferimento. I numeri attesi sono in [matrice](schema-matrix.md). Negare [ciclo, riferimento esterno, composizione e proprietà sconosciuta](../examples/schema-invalid.json) senza fetch. Questi ultimi documenti sono ingressi negativi del doppio di test e non vengono serviti.

Il produttore emette JSON Schema dichiarato. Il doppio di test interpreta solo i costrutti dei vettori. In produzione non esiste un caricatore di documenti generici. Gli oggetti e gli array annidati vengono provati sugli input originali `array` e `array-errore`, senza attribuirli alle righe piatte dei due domini V. `decimali` è CSV. L'esempio OUF `numero` verifica H dei vincoli decimali già racchiusi in oggetti. La conversione e il controllo del lessico appartengono ai consumatori.

## Riproduzione offline

Eseguire dalla radice con Go 1.27.4 locale. Per la matrice occorrono Python con jsonschema locale e la directory dei contratti sintetici passata in `$Corpus`, contenente `contratto` e `contratto-v2`. Non avviare generatori. Impostare `$NewCsv` a un file nuovo per il carico.

```powershell
$env:GOPROXY='off'
$env:GOTOOLCHAIN='local'
go test ./...
go test ./... -run "Schema|Projection|V5"
python -B -X utf8 docs/check_schema.py $Corpus
python -B -X utf8 docs/check_return.py
$env:GOMAXPROCS='4'
go test -count=1 -v -timeout 15m -run '^TestSchemaLoad$' -args -schema-samples $NewCsv
```

Per rigenerare intenzionalmente la coppia impostare `OUF_TEST_UPDATE_VECTORS=1` solo per `go test -count=1 -run '^TestSchemaV5Profiles$'`, poi disattivarlo. Per aggiornare la matrice aggiungere `--write` a check_schema dopo revisione. Il confronto normale non scrive gli originali.

### Prova integrata locale con controparti simulate

```powershell
go test -v -count=1 ./... -run '^TestSchema(V5Pair|MixedConsumer|CursorRecovery|ProfileOpenAPI)$'
```

1. Usare seme 73 e orologio fissato al primo maggio 2026 ore 12 UTC. Due create per fonte, generazione periodica ferma, doppia lettura SCHEMA con riavvio. Contatori client ITEMS e run a zero. Il test separato del 403 è una sonda negativa. Le epoche e le chiavi casuali per i cursori restano indipendenti.
2. Solo per pratiche nuove, fonte e versione ammesse, fissare `ouf.row-model.v2`, `ouf.mapping-bundle.v1`, `ouf.lot-outcome.v1`. Il doppio respinge selezioni miste, v1 al posto di v2 e proprietà sconosciute. La verifica della busta `publication,mapping,evidence`, le attestazioni I/U e la decisione THS precedono l'attivazione reale e restano a 32/34/35/36.
3. Attivare separatamente i due lettori simulati. Snapshot in due pagine da una riga, INCLUDE id e tipo. Aggiornamento e tombstone su sportelli, deriva isolata, avanzamento di recapiti. Ripristinare la versione nota, ricontrollarla, attendere il Retry-After simulato di due secondi, riprendere dallo stesso cursore. Dopo riavvio arriva solo la revisione successiva. Ripetere a seme e orologio identici.
4. Su v1 e v5-active il test tronca logicamente un append prima del commit, simula timeout e perdita della risposta dopo commit, riapre il journal, confronta i byte del replay e rifiuta selezione o limite discordanti. Una sola finestra persistente per cursore. Revoca simulata dopo 429, nessuna nuova richiesta del client, vecchio bearer negato dopo rotazione. Il test copre la finestra del mock. Effetti del run, revoca distribuita, ACK durevoli e visibilità sono esterni.

Per l'integrazione composta 37 deve fornire il comando del proprio banco isolato e le revisioni congelate. Scambiare la coppia con 32/36, gli esiti con 38 e i campioni con 33. Verificare con 37 PostgreSQL popolato, migrazioni e scritture candidate sui servizi proprietari, immagini precedenti esatte con i rispettivi profili, letture, scritture, retry e revoche. Non sono disponibili in questo repository un orchestratore della composizione o un profilo del sito.

### D-080

Nessuna migrazione o dipendenza SQL. Il profilo è caricato all'avvio senza campi persistenti aggiuntivi. Profilo storico con journal v1 e fixture V3 disattivate. Il test estrae con git archive i sorgenti di produzione dalla base assegnata `990b3a7384bdcaee4a0b1b21e322905cafa17ee2` in area temporanea. Usa lo stesso driver di test per due binari Go. Il precedente crea v1, scrive e fissa il cursore. Il candidato attivo aggiorna e registra la finestra. Si riavvia lo stesso binario precedente senza il parametro, sui due journal popolati, senza reset. Verificare SCHEMA v1 identico, replay candidato identico, nuova scrittura e retry della revisione 3. Prova locale sui sorgenti, senza attestazione dell'immagine in esercizio. Prima di un ritorno isolare le pratiche nuove, fermare gli scrittori e preservare revoche e ACK. Non dichiarare rollbackCompatible sulla base di questa prova.

## Misure per 33 e 37

[Campioni sintetici](schema-samples.csv) su Windows amd64, Go 1.27.4, GOMAXPROCS 4, stesso seme e orologio per entrambi i profili. 3.000 processi logici indicizzati, 100 goroutine utente e 3.000 record nel journal. Il test estende in isolamento il dominio a 1.000 proprietà. Nessuna abilitazione di quel dominio in configurazione. Il ritardo è di 25 ms per direzione, senza perdita o limite di banda. Ogni misura comprende attesa del lock, gestore HTTP in memoria, serializzazione e i due ritardi. Nessun socket, IAM o DB esterno. Pagina SNAPSHOT completa di un record. Le pagine v1 misurano il flusso storico separato. Nessuna pratica nuova viene avviata a flag spento.

| Fase | n per profilo | p99 spento ms | p99 acceso ms | Riavvio spento / acceso ms |
|---|---:|---:|---:|---:|
| SCHEMA | 3000 | 339,932 | 431,057 | 60,402 / 58,588 |
| Pagina | 3000 | 857,056 | 800,101 | 31,309 / 28,393 |
| Stato pratica, decisione | — | N/D | N/D | 32/33 e THS |
| ACK durevole, visibilità | — | N/D | N/D | 34/35, misura composta 33/37 |

Per correlare usare revisione, seme, enabled, process e user, con stage per tratto. Latenze grezze in µs. p99 alla posizione 2970 su 3000 ordinati. Due gruppi da 1.500 per fase, primo gruppo drenato prima del riavvio, zero eventi pendenti a ogni riapertura. 12.000 HTTP 200, zero errori e zero 429 sotto carico. Il 429 funzionale è in una prova distinta. Nessuna soglia p99 o decisione di rilascio, D-135 §4.

## Rinvii D-082

| ID e riga della matrice sprint-03 | Evidenza locale ripetibile | Da comporre |
|---|---|---|
| PET-gateway-025 · matrix-gateway.md 39 | TestSchemaV5Pair e test Projection su selezione, pagine e cursore | 36/38 confrontano profilo autorizzato, richiesta effettiva e risposta |
| PET-ingestion-061 · matrix-ingestion.md 107 | TestSchemaV5Pair blocca la sola fonte divergente, TestSchemaLoad misura il carico separatamente | 34/37 iniettano deriva durante carico composto e verificano assenza di coercizione |
| PET-ingestion-063 · matrix-ingestion.md 109 | TestSchemaCursorRecovery e check_return su finestra e continuità dopo riavvio | 34/35 confrontano due run, checkpoint, consegne e definitivi |

Le righe sono riferimenti per il coordinatore. Nessun aggiornamento della matrice esterna o attestazione CI remota.
