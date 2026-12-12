# Registro della configurazione (D-065)

| Archivio | Contenuto | Segreti | Cattura e ripristino |
|---|---|---|---|
| Directory dati (`OUF_MOCK_DATA_DIR`) | Journal degli eventi e degli schemi, epoca e chiave HMAC delle posizioni | Sì: la chiave delle posizioni, che non va pubblicata | Dati di prova rigenerabili. Si possono non catturare; il ripristino è un `reset` (invalida le posizioni dei consumatori: `POSITION_LOST` voluto) |
| File dei token | Bearer di lettura e di amministrazione | Sì | Custodia dell'installazione; rotazione con riavvio. Il consumatore ouf riceve il bearer di lettura solo per riferimento (`credentialRef`) |
| File di dominio | Collezioni, campi, generatori | No | Versionato nella configurazione dell'installazione |
| `OUF_MOCK_SCHEMA_PROFILE` | Enum di processo, predefinito `disabled`. `v5` e `v5-description` espongono SCHEMA, `v5-active` consente anche il normale percorso ITEMS su fixture | No | Catturare col profilo, digest del dominio e revisione. Riavviare col profilo corrispondente. Sul predecessore omettere il parametro e isolare prima gli accessi V |
| `examples/domain-v5-{sportelli,recapiti}.json` | Due file di dominio v1, dichiarazioni sintetiche con generatori, una directory dati per fonte | No | Versionare e montare il file esatto in sola lettura. Ripristinare gli stessi byte insieme al relativo journal, senza scambiare le directory |
| `examples/schema-*.json`, `docs/schema-profile.patch.json`, `docs/schema-matrix.md` | Vettori HTTP e di errore, estensione OpenAPI e matrice sintetica | No | Versionati. Rigenerare i due corpi con `OUF_TEST_UPDATE_VECTORS=1` (solo test, assente di default), la matrice con `--write`. Verificare come in [SCHEMA](SCHEMA.md) |
| `docs/schema-samples.csv`, `-schema-samples` | Percorso facoltativo di nuovo file CSV di test, tempi per indice di processo, utente e fase, stato e dimensione | No | Versionare la misura di riferimento. Produrre una nuova misura su un percorso libero. Senza parametro la prova è saltata |
| `-schema-corpus`, argomento corpus di `check_schema.py` | Percorso facoltativo ai contratti sintetici in sola lettura | No | Fornire lo stesso export e verificare le 51 impronte. Nessuna copia del corpus nel mock |
| `-schema-return-dir`, `-schema-return-stage` | Directory temporanea privata di prova e fase `prepare`, `candidate`, `return` impostate da `check_return.py` | Sì, chiave effimera interna alle posizioni | Nessuna pubblicazione o cattura. Eliminazione automatica alla fine del test, ripetere da zero. Durante la prova riusare i journal in situ, senza reset |
