import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";
import { embedSnippets, embedLabel } from "@/lib/embed";
import { CANONICAL_HOST } from "@/lib/public-origin";

// Сниппет для встраивания бейджа живёт на ДВУХ поверхностях: публичной
// странице (её видит гость) и панели настроек (её видит владелец, который
// как раз и вставит бейдж к себе). Две копии одной строки разъезжаются —
// поэтому строит их один helper, а тест ниже это и стережёт.
describe("embedSnippets", () => {
  const base = `https://${CANONICAL_HOST}`;

  it("builds page/badge URLs on the canonical public host", () => {
    const s = embedSnippets("survival", "Survival SMP");
    expect(s.pageUrl).toBe(`${base}/s/survival`);
    expect(s.badgeUrl).toBe(`${base}/s/survival/badge.svg`);
  });

  it("wraps the badge in a link back to the status page (HTML)", () => {
    const s = embedSnippets("survival", "Survival SMP");
    expect(s.html).toBe(
      `<a href="${base}/s/survival"><img src="${base}/s/survival/badge.svg" alt="Survival SMP live TPS on TrueTick" height="40"></a>`,
    );
  });

  it("builds a markdown embed that links back to the status page", () => {
    const s = embedSnippets("survival", "Survival SMP");
    expect(s.markdown).toBe(
      `[![Survival SMP live TPS](${base}/s/survival/badge.svg)](${base}/s/survival)`,
    );
  });

  it("falls back to the slug when the server has no label", () => {
    expect(embedSnippets("survival", "").html).toContain('alt="survival live TPS on TrueTick"');
    expect(embedSnippets("survival", "   ").markdown).toContain("[![survival live TPS]");
  });

  // Метка приходит из MOTD — произвольный текст игрока. Без обработки он
  // ломает ровно ту строку, которую человек копирует к себе на сайт.
  describe("label sanitising (the MOTD is arbitrary player text)", () => {
    it('escapes the double quote that would close the alt attribute early', () => {
      const s = embedSnippets("survival", 'Bob"s "cool" server');
      expect(s.html).toContain('alt="Bob&quot;s &quot;cool&quot; server live TPS on TrueTick"');
      // и ни одной сырой кавычки внутри значения атрибута
      expect(s.html.match(/alt="[^"]*"/)?.[0]).toBe(
        'alt="Bob&quot;s &quot;cool&quot; server live TPS on TrueTick"',
      );
    });

    it("escapes < and > so a label can't inject markup into the snippet", () => {
      expect(embedSnippets("survival", "<script>x</script>").html)
        .toContain("alt=\"&lt;script&gt;x&lt;/script&gt; live TPS on TrueTick\"");
    });

    it("neutralises the bracket that would truncate the markdown link text", () => {
      const s = embedSnippets("survival", "Skyblock [S3]");
      expect(s.markdown).toBe(
        `[![Skyblock （S3） live TPS](${base}/s/survival/badge.svg)](${base}/s/survival)`,
      );
    });

    it("strips Minecraft colour codes — they render as literal junk in a README", () => {
      expect(embedLabel("§aGreen §lBold", "slug")).toBe("Green Bold");
      expect(embedLabel("§x§f§f§0§0§0§0Gradient", "slug")).toBe("Gradient");
    });

    it("collapses newlines and runs of spaces (a two-line MOTD is one alt text)", () => {
      expect(embedLabel("Line one\nLine  two", "slug")).toBe("Line one Line two");
    });

    it("caps a runaway label instead of pasting a wall of text into a README", () => {
      const long = "x".repeat(200);
      const label = embedLabel(long, "slug");
      expect(label.length).toBeLessThanOrEqual(60);
      expect(label.endsWith("…")).toBe(true);
    });

    it("falls back to the slug when the label is nothing but colour codes", () => {
      expect(embedLabel("§a§l", "survival")).toBe("survival");
    });
  });
});

// Дрейф между копиями — это класс, который уже кусал проект (см. правило про
// «копия дрейфует от продукта»). Тест читает исходники: строку встраивания
// собирает helper, а не каждая поверхность по-своему.
describe("no second copy of the embed markup", () => {
  const read = (...p: string[]) => fs.readFileSync(path.join(process.cwd(), ...p), "utf8");

  it("PublicStatus and ServerSettings both build snippets through lib/embed", () => {
    const publicStatus = read("components", "PublicStatus.tsx");
    const settings = read("components", "server", "ServerSettings.tsx");
    expect(publicStatus).toMatch(/from\s+"@\/lib\/embed"/);
    expect(settings).toMatch(/from\s+"@\/lib\/embed"/);
  });

  it("neither surface hand-rolls an <img …badge.svg> string of its own", () => {
    for (const f of [["components", "PublicStatus.tsx"], ["components", "server", "ServerSettings.tsx"]]) {
      const src = read(...f);
      // единственный источник строки "/badge.svg" — helper; поверхности его зовут
      expect(src, `${f.join("/")} builds its own badge URL`).not.toMatch(/badge\.svg/);
    }
  });
});
