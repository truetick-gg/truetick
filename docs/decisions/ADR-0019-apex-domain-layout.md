# ADR-0019: Сайт/панель/webhooks на апексе truetick.gg, app. — редирект

- **Статус:** Accepted
- **Дата:** 2026-06-11
- **Amended by:** [ADR-0046](ADR-0046-region-less-hostnames-per-server-dns.md) (апекс дополнительно несёт пер-сервер A-записи для безрегионных адресов серверов, не только сайт)

## Контекст

[ADR-0015](ADR-0015-brand-domain-truetick.md) зафиксировал DNS-layout go-live как `app.truetick.gg` (панель/webhooks) + wildcard `*.truetick.gg` (MC-серверы). Однако SEO-обвязка лендинга (canonical в `web/app/layout.tsx`, sitemap, robots, JSON-LD, OG) собрана под **апекс** `https://truetick.gg`. Расхождение всплыло при go-live (настройка Cloudflare): задеплой мы на `app.`, canonical/sitemap указывали бы на апекс, который ничего не отдаёт — битые шары и конфликт для индексации.

## Решение

**HTTP-сайт (лендинг + панель + `/webhooks/*`) живёт на апексе `truetick.gg`; `app.` и `www.` — постоянные редиректы на апекс.** Wildcard `*.truetick.gg` остаётся за MC-серверами (raw TCP, wake-прокси) без изменений; wildcard апекс не покрывает, поэтому конфликта нет.

- `.env.prod`: `DOMAIN=truetick.gg` (апекс, без `app.`).
- `Caddyfile`: основной site-block `{$DOMAIN}` + redirect-блоки `app.{$DOMAIN}` и `www.{$DOMAIN}` (Caddy выпускает TLS на все три).
- Webhook-URL платёжек: `https://truetick.gg/webhooks/paddle` / `.../webhooks/crypto`.
- DNS (Cloudflare): A-записи `@`, `app`, `*` → IP бокса.

## Альтернативы

- **Оставить сайт на `app.`, поменять canonical в коде.** Отвергнуто: правки по всему `web/` (layout/sitemap/robots/jsonld/OG) против одной env-переменной + двух строк Caddyfile; апекс как лицо бренда — стандарт, короче в маркетинге, и единый канонический домен без поддоменного дубля чище для SEO (в духе дополнения ADR-0015 «канонический домен один»).
- **Сайт и на апексе, и на `app.` без редиректа.** Отвергнуто: дубль контента для индексации.

## Последствия

- **+** Код не трогаем (canonical уже верный); URL короче; SEO-разметка и реальный адрес совпадают.
- **−** Поддоменная запись `app.` остаётся в DNS только ради редиректа; ссылки на `app.truetick.gg` в ранних доках устаревают (deploy.md / go-live-guide.md обновлены этим же ADR).
- **Влечёт:** Paddle webhook регистрировать сразу на `https://truetick.gg/webhooks/paddle`; uptime-мониторинг — на апекс; деталь DNS-layout в ADR-0015 в этой части заменена.
