import { CANONICAL_HOST } from "@/lib/public-origin";

// Строки для встраивания live-TPS бейджа. Один источник на две поверхности:
// публичную страницу /s/[slug] (её видит гость) и панель настроек сервера
// (её видит владелец — тот, кто и вставит бейдж к себе). Раньше строки жили
// только в PublicStatus.tsx, и владелец натыкался на них, лишь открыв свою же
// публичную страницу; вторая копия в панели неизбежно разъехалась бы с первой.
//
// URL всегда на канонический публичный хост, а не на origin текущего запроса:
// сниппет уезжает в чужой README, где `localhost:3000` из dev-сессии
// бесполезен.

const MAX_LABEL = 60;

/**
 * Метка сервера для alt-текста и подписи markdown-ссылки.
 *
 * Приходит из MOTD — произвольного текста игрока, — поэтому чистится:
 * §-коды цвета (в README они выглядят мусором), переводы строк и лишние
 * пробелы, длина. Возвращает `slug`, если после чистки не осталось ничего.
 */
export function embedLabel(raw: string, slug: string): string {
  const cleaned = (raw ?? "")
    // §x§f§f§0§0§0§0 (hex-градиент) и обычные §a/§l — обе формы
    .replace(/§[0-9a-fk-orx]/gi, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return slug;
  return cleaned.length > MAX_LABEL ? `${cleaned.slice(0, MAX_LABEL - 1)}…` : cleaned;
}

// Значение HTML-атрибута: кавычка в MOTD закрыла бы alt="" раньше времени,
// а угловые скобки позволили бы метке дописать разметку в чужую страницу.
function htmlAttr(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

// Подпись markdown-ссылки: `]` обрывает [текст](url) на середине. Экранировать
// нечем — синтаксис markdown не имеет escape внутри ![]-подписи, который
// одинаково понимали бы GitHub, Discord и рендереры Modrinth, — поэтому
// заменяем на полноширинные скобки: выглядит как скобка, не ломает ссылку.
function mdLabel(s: string): string {
  return s.replace(/\[/g, "（").replace(/\]/g, "）");
}

export type EmbedSnippets = {
  pageUrl: string;
  badgeUrl: string;
  html: string;
  markdown: string;
};

export function embedSnippets(slug: string, rawLabel: string): EmbedSnippets {
  const label = embedLabel(rawLabel, slug);
  const pageUrl = `https://${CANONICAL_HOST}/s/${slug}`;
  const badgeUrl = `${pageUrl}/badge.svg`;
  return {
    pageUrl,
    badgeUrl,
    html: `<a href="${pageUrl}"><img src="${badgeUrl}" alt="${htmlAttr(label)} live TPS on TrueTick" height="40"></a>`,
    markdown: `[![${mdLabel(label)} live TPS](${badgeUrl})](${pageUrl})`,
  };
}
