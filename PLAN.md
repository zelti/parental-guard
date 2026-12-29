# Parental Guard — Plan del proyecto

Control parental basado en **AdGuard Home**: limitar por tiempo y horario el uso de servicios
(YouTube, TikTok, etc.) por equipo/persona, con interfaz web protegida por usuario y clave.

> El proyecto se construye con **agflow**: sesiones de agentes trabajan tickets en worktrees propios
> (adaptador `go`, tablero local). Las reglas de trabajo están en `AGENTS.md`.

---

## 1. Contexto e infraestructura

| Elemento | Valor |
|---|---|
| AdGuard Home | Raspberry Pi 4 en la red local (dirección configurada por entorno) |
| Pi | Cortex-A72, `aarch64` (64 bits), ~4 GB RAM (3.7 GiB), Ubuntu |
| Producción | Imagen Docker `linux/arm64` corriendo en la Pi |
| Desarrollo | PC con CachyOS, Go 1.27, Docker + buildx, Neovim/LazyVim |
| Zona horaria | `America/Santiago` (reinicio diario de contadores) |
| Carpeta | `~/Proyectos/go-projects/parental-guard` |

LazyVim ya tiene los extras `lang.go` y `dap.core`. Las herramientas (`gopls`, `delve`, `gofumpt`,
`goimports`) las instala Mason (verificar con `:Mason`).

---

## 2. Decisiones tomadas

- **Lenguaje: Go.** Binario único, imagen ~20 MB, poco consumo, compilación cruzada simple a arm64.
- **Stack previsto:** `net/http` (ServeMux de Go 1.22+), `html/template` (+ htmx opcional),
  SQLite sin CGO (`modernc.org/sqlite`), `bcrypt` para claves.
- **Fuente de datos: la API REST de AdGuard Home**, no el archivo de log:
  - `GET /control/querylog?older_than=…&limit=…` → consultas DNS (cliente, dominio, hora, motivo).
  - `GET /control/blocked_services/all` → catálogo de servicios con sus dominios/reglas.
  - `GET /control/clients` y `GET /control/dhcp/status` → equipos conocidos y concesiones DHCP (solo lectura, para el buscador del paso 3, #13).
  - `GET /control/filtering/status` → reglas personalizadas actuales (`user_rules`).
  - `POST /control/filtering/set_rules` → escribir reglas personalizadas.
- **Bloqueo:** reglas `||dominio^$client=IP1|IP2` (o `||dominio^` sin modificador en modo compartido sin equipos)
  dentro de un bloque delimitado `! parental-guard:begin` … `! parental-guard:end` para no tocar las reglas del
  usuario (`set_rules` reemplaza la lista completa → leer, modificar solo nuestro bloque, escribir).
  Decisiones de implementación (ticket #8):
  - Solo se usan reglas simples `||dominio^` del catálogo de AdGuard; las líneas se consolidan, deduplican por
    dominio y ordenan entre todas las reglas activas para garantizar idempotencia.
  - Una regla `active` bloquea cuando `BlockedNow` está puesto, cuando el consumo es `>= EffectiveLimit(DailyLimitMinutes)`
    o cuando estamos fuera de horario. En modo `per_device` con bolsa agotada se bloquea solo esa IP; en modo
    compartido o fuera de horario se bloquean todos los equipos de la regla (o todos si no define equipos).
  - Horario por día de la semana (zona horaria configurada): si hoy tiene franjas se permite solo cuando
    `Start <= minuto < End`; si hoy no tiene franjas no hay restricción horaria ese día.
  - Gestión del bloque: se añade al final si no existía (las excepciones `@@` del usuario se conservan intactas y
    pueden interactuar según el orden de AdGuard), se reemplaza en su sitio si existía, se elimina entero cuando
    queda vacío y no se llama a `set_rules` si no hubo cambios. Ante marcadores incompletos, duplicados o en desorden
    se aborta sin escribir. Existe una ventana residual de milisegundos inherente a `set_rules` si el usuario edita
    sus reglas manualmente entre nuestra lectura y escritura.
  - El `Enforcer` serializa las sincronizaciones con un mutex; el worker la ejecuta tras cada tick (incluso si el
    querylog falló) y los handlers de estado y ajustes la invocan de forma best-effort para efecto inmediato (si
    AdGuard falla, el cambio queda en SQLite, se registra un aviso y el siguiente tick reintenta).
- **Servicios:** desde el catálogo de AdGuard; dominios propios quizás más adelante.
- **Tiempo compartido dentro de una regla:** todos los servicios de la regla consumen la misma bolsa.
  Ej.: regla "Saul" con YouTube + TikTok y 2 h → 1 h 30 min de YouTube + 30 min de TikTok = límite
  cumplido, y se bloquean **todos** los servicios de la regla. Un minuto con actividad en varios
  servicios cuenta **una sola vez**. Para límites separados por servicio se crean reglas distintas
  (ej. "Saul-YouTube", "Saul-TikTok").

## Configuración y `.env`

- **Origen de la configuración:** variables de entorno. Al arrancar, el programa lee `.env` de la carpeta
  de trabajo (la del proyecto) y copia al entorno solo las variables que aún no estén definidas. Así no hace
  falta exportar `ADMIN_PASSWORD` a mano. Si el archivo no existe no pasa nada. Una variable ya definida en el
  entorno gana sobre el archivo, aunque esté vacía.
- **Plantilla:** `.env.example` lista todas las variables sin valores reales. `.env` está en `.gitignore` y no
  se versiona.
- **Pasos para el sitio de develop:** copiar `.env.example` a `.env` en la carpeta del proyecto, poner
  `ADMIN_PASSWORD`, reiniciar la app (el `.env` se lee solo al arrancar) y comprobar que `/login` ya no avisa
  de panel cerrado. Cada worktree necesita su propio `.env`, porque no se versiona.

## 3. Conteo de tiempo (propuesta)

Idea original: cada minuto revisar si hubo peticiones al servicio en el último minuto y sumar 1.

Problemas detectados:
1. **Caché DNS** del dispositivo → minutos de uso real sin consultas (cuenta de menos).
2. **Ruido de fondo** (apps/Android consultan dominios de YouTube sin uso real) → cuenta de más.

Propuesta (configurable por regla):
- Leer el querylog de forma incremental (cursor = última entrada procesada).
- Un minuto es **activo** si tuvo ≥ *X* consultas al servicio (por defecto 2).
- Tiempo usado = minutos activos + **huecos de ≤ *N* minutos** entre minutos activos (por defecto 3).
- Las consultas ya bloqueadas por AdGuard (`reason` que empieza con `Filtered`) no cuentan.
- Opcional: bajar `cache_ttl_max` en AdGuard para que los clientes consulten más seguido.

Decisiones de implementación del worker (`internal/tracker`, ticket #7):
- **Umbral por servicio:** un minuto es activo si *algún* servicio de la regla tiene consultas a ≥ *X* **dominios distintos** en ese minuto; dos apps con una consulta cada una no suman. Varios servicios activos en el mismo minuto cuentan una vez.
- **Conteo ajustado con el querylog real (ticket #11):** analizando ~110.000 consultas reales se vio que (1) cada resolución
  manda 1, 2 o 4 consultas según el equipo (A, AAAA, HTTPS…), así que contar consultas crudas depende del aparato; (2) una
  pestaña de YouTube abierta sin reproducir resuelve `www.youtube.com` cada ~5 min y `accounts.youtube.com` cada ~10
  (`log_event`, `generate_204`, `RotateCookies`) y con el conteo viejo sumaba todo el tiempo; (3) una TV reproduciendo
  solo hace un ping a `s.youtube.com` cada ~5 min, y el conteo viejo le contaba menos de la mitad. Reglas actuales:
  - Las consultas repetidas a un mismo dominio en un minuto cuentan una vez (*X* = dominios distintos; columna
    `min_queries_per_min` sin migración). Por defecto *X* = 1 y hueco *N* = 5.
  - **Dominios de fondo** que nunca cuentan: `youtube.com`, `www.youtube.com`, `m.youtube.com`, `accounts.youtube.com`
    (coincidencia exacta). Viendo o navegando siempre aparecen otros dominios (miniaturas, video, `s.youtube.com`).
  - **Un minuto activo aislado no cuenta:** el primero de una racha queda pendiente y se suma, con el hueco, al llegar
    el segundo a ≤ *N* minutos. Filtra consultas sueltas de apps (p. ej. una miniatura cada varias horas).
  - Resultado sobre los datos reales (uso real conocido → contado): Chromebook con pestaña parada ~10–13 → 13 (antes 32);
    TV ~310 → 291 (antes 143); TV ~80 → 92 (antes 12). Las reglas creadas antes conservan sus valores (2 y 3): conviene
    editarlas en el asistente.
- **Equipos:** si la regla tiene equipos, solo cuentan esas IPs; si no tiene ninguno, cuentan todos los clientes. En modo `per_device` la bolsa es la IP del cliente.
- **Cursor en frontera de minuto:** cada tick (30 s) procesa solo minutos completos (con 5 s de gracia) y guarda como cursor el inicio del primer minuto sin procesar; el minuto en curso se relee en el tick siguiente. Sin cursor se parte desde las 00:00 de hoy. Consumo y cursor se guardan en una transacción.
- **Huecos:** un hueco de 0 a *N* minutos entre dos minutos activos del mismo día se suma al llegar el siguiente minuto activo. El hueco final no cuenta y no se rellena entre días. La racha (último minuto activo y si está pendiente) se guarda en memoria: tras un reinicio se puede perder como mucho un hueco y un minuto.
- **Medianoche:** el primer tick y cada cambio de fecha (zona horaria configurada) purgan consumos y ajustes de días anteriores.

## 4. Modelo: la "Regla"

Una regla agrupa todo bajo un **nombre único** (ej. "Saul"). Se crea con un **asistente (wizard)**:

| Paso | Contenido | Estado |
|---|---|---|
| 1 | Nombre único (identificador de la regla) | ✅ definido |
| 2 | Uno o varios servicios que integran la regla | ✅ definido |
| 3 | Equipos: buscador con autocompletado (clientes de AdGuard, querylog y concesiones DHCP) y agregado manual de IPs, con etiqueta opcional (#13); modo de conteo (compartido / por equipo). Por MAC, rangos y exclusiones: a futuro | ✅ definido (#6) |
| 4 | Límite diario, parámetros de detección y franjas horarias por día de la semana (`HH:MM-HH:MM`, varias por día). Sin franjas = sin restricción horaria; aplicadas por el worker de bloqueo | ✅ definido (#6, #8) |

- Las reglas se listan en una **tabla** con interruptor **activar/desactivar**.
  Desactivar quita sus bloqueos de AdGuard de inmediato.
- Implementación propuesta del wizard: la regla se guarda como **borrador** (desactivada) desde el
  paso 1 y cada paso la completa. Editar reutiliza los mismos pasos.

## 5. Temas pendientes de decidir

- [x] Varios servicios en una regla → tiempo **compartido** (ver sección 2).
- [x] **Para desarrollar basta con 1 equipo de pruebas.** La identificación definitiva de equipos
      (MAC, DHCP, TVs, tablet) se resuelve cuando el sistema esté avanzado.
      Equipo de pruebas: **PC de desarrollo** (wlan0), que ya usa el servidor AdGuard Home como DNS por defecto.
      Ojo: el DNS seguro (DoH) del navegador debe estar desactivado o las consultas no pasan por AdGuard.
- [x] Paso 3, identificación (a futuro): **por MAC** (los equipos no tienen IP fija ni reserva). La app traduce MAC → IP actual.
- [ ] Origen de MAC → IP: propuesta = mover el DHCP del router Movistar a AdGuard y leer los leases con
      `GET /control/dhcp/status` (alternativa: tabla ARP de la Pi con `network_mode: host`).
- [ ] Equipos de la casa: 2 TVs **compartidas** (sala y dormitorio), tablet (con SIM, MAC posiblemente
      aleatoria), Nintendo Switch, PC. Definir cómo tratar las TVs compartidas.
- [x] Paso 4: límites diarios y horarios por día de la semana (#6).
- [x] **Botones del día** (aprobado): en el detalle de cada regla, por cada bolsa de tiempo:
      **+15 min**, **+30 min**, **+60 min**, **Bloquear ya** (el permitido de hoy queda en 0) y
      **Quitar ajustes** (vuelve al límite normal). Son ajustes que valen solo para el día;
      a medianoche se reinician con el contador.
- [x] **Modo de conteo por regla** (aprobado), se elige en el paso 3 del asistente:
      - **Compartido** (por defecto): una sola bolsa de tiempo para todos los equipos de la regla.
      - **Por equipo**: cada equipo tiene su propia bolsa con el mismo límite; al agotarla se bloquea
        solo ese equipo. Útil para las TVs u otros equipos compartidos.
- [ ] Usuarios del panel: ¿solo admin o varios? ¿los niños pueden ver su tiempo restante?
- [x] **Login del panel** (#4): un único administrador con `ADMIN_USER` (por defecto `admin`) y
      `ADMIN_PASSWORD`. Sin ella el programa arranca, pero el panel queda **cerrado** (nadie puede
      entrar y `/login` lo avisa). La clave se guarda solo como
      hash bcrypt en memoria. Sesiones en memoria (cookie `HttpOnly`, `SameSite=Lax`, 12 h de duración
      absoluta): se pierden al reiniciar, lo que basta para una sola Pi. Límite de 5 intentos fallidos
      por IP con bloqueo de 1 minuto. Detrás de un proxy inverso todas las peticiones compartirían IP.
- [ ] Avisos (Telegram, correo…) al llegar al límite.
- [ ] Evasión: DNS cifrado (DoH / DNS privado de Android), forzar puerto 53 en el router.
- [ ] Historial / estadísticas por día y semana.
- [ ] Acceso al panel: solo LAN o también desde fuera (VPN/Tailscale/HTTPS).
- [ ] AdGuard en la Pi: ¿Docker o nativo? puerto, usuario/clave de la API.

## 6. Fases de desarrollo

Cada fase deja algo funcionando y se traduce en uno o más tickets de agflow.

| Fase | Qué se construye | Piezas de Go |
|---|---|---|
| 0 | Esqueleto: `go mod init`, `cmd/parental-guard`, config por entorno (`PORT`), CI | módulos, paquetes, `go test` |
| 1 | CLI que lee el querylog del AdGuard real | structs, JSON, `net/http`, manejo de errores |
| 2 | Base de datos de reglas | `database/sql`, SQLite, interfaces |
| 3 | Servidor web con login | `ServeMux`, `html/template`, cookies, middleware |
| 4 | Wizard y tabla de reglas | formularios, validación, flujo de varios pasos |
| 5 | Worker de conteo de tiempo | goroutines, `time.Ticker`, `context` |
| 6 | Bloqueo en AdGuard | idempotencia, tests table-driven |
| 7 | Docker y despliegue en la Pi | compilación cruzada arm64, builds multi-stage |

Orden sugerido: fase 0 → fase 1 (valida temprano que la API de AdGuard responde como esperamos).

## 7. Estructura de carpetas prevista

```
parental-guard/
├── cmd/parental-guard/   # main.go
├── internal/
│   ├── adguard/          # cliente de la API de AdGuard
│   ├── store/            # SQLite
│   ├── tracker/          # worker de conteo y bloqueo
│   ├── config/           # variables de entorno
│   └── web/              # handlers, templates, estáticos
├── Dockerfile
├── docker-compose.yml
└── PLAN.md
```

## 8. Advertencias conocidas

- El bloqueo por DNS no corta conexiones ya abiertas: puede tardar 1–5 min en notarse.
- El DNS cifrado del navegador o de Android se salta AdGuard.
- Las IPs cambian si el dispositivo usa MAC aleatoria o no tiene reserva DHCP.
