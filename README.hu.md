# BP Tranzit

A BP Tranzit [MCP](https://modelcontextprotocol.io)-szerver, amellyel az AI-asszisztensek élő BKK-adatokból válaszolnak a budapesti közlekedéssel kapcsolatos kérdésekre.

Nem hivatalos projekt, a BKK nem készítője, üzemeltetője vagy támogatója.

## Használat

Add hozzá ezt a címet az asszisztensedhez saját MCP-szerverként. Sem belépés, sem kulcs nem kell hozzá.

```
https://mcp.bptranzit.hu/mcp
```

A lépéseket a [bptranzit.hu](https://bptranzit.hu) írja le ChatGPT-hez, Claude-hoz, Geminihez, Muse-hoz és Grokhoz. A szerver ingyenes, és hívónként korlátozott, hogy mindenkinek jusson. Az [adatkezelési tájékoztató](https://bptranzit.hu/adatvedelem/) és a [felhasználási feltételek](https://bptranzit.hu/feltetelek/) erre a szerverre vonatkoznak.

## Mit tud?

- megállót keres név alapján, vagy egy hely közelében;
- megmutatja a következő indulásokat, a késésekkel együtt;
- útvonalat tervez két megálló között, a környező településekre is, a járatok színével jelölt, kész szöveges sorokkal, kérésre pedig kártyán mutatja, ahol az asszisztens ezt támogatja (MCP Apps);
- felsorolja az aktuális zavarokat és tereléseket.

Csak olvas, semmit nem módosít. Utcacímet nem keres: arra kéri az asszisztenst, hogy válasszon hozzá egy közeli megállót, és mondja meg, melyiket. Jegyet nem vesz, és a közbringákról sem tud.

A szerver nem naplózza, hogy ki mit kérdezett és hol van. A megállót vagy a helyzetet a BKK-nak küldi el, mert abból lesz a válasz. A BKK válaszait a memóriában tartja, a megállókat legfeljebb egy napig, de nem köti őket a kérdezőhöz.

Saját szervert is futtathatsz: a telepítés, a beállítások és a fejlesztői tudnivalók az [angol leírásban](README.md) vannak.

A kód licence [MIT](LICENSE). *Adatok forrása: BKK Zrt., CC BY 4.0.*

A külső projektekhez kapcsolódó köszönetnyilvánítás és licencinformáció a [NOTICE](NOTICE) fájlban található.
