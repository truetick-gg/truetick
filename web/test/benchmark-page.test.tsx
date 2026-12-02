import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import Page from "@/app/(marketing)/benchmarks/cpu-oversell/page";
import Index from "@/app/(marketing)/benchmarks/page";
import { GET } from "@/app/(marketing)/benchmarks/cpu-oversell/data.json/route";
import { benchmarkJsonLd } from "@/lib/jsonld";
import { benchRun, arm, oversellRatio } from "@/lib/bench";
import sitemap from "@/app/sitemap";

// Страница существует ради того, чтобы на неё ссылались, а ссылаются на
// проверяемое. Тесты держат ровно это: числа приходят из данных, метод и
// границы напечатаны, сырой файл отдаётся.
describe("/benchmarks/cpu-oversell", () => {
  it("prints the measured numbers from the data, not typed-in copy", () => {
    render(<Page />);
    const d = arm("dedicated"), o = arm("oversubscribed");
    expect(screen.getAllByText(new RegExp(`${d.stats.msptAvg}\\s*ms`)).length).toBeGreaterThan(0);
    expect(screen.getAllByText(new RegExp(`${o.stats.msptAvg}\\s*ms`)).length).toBeGreaterThan(0);
    expect(screen.getAllByText(new RegExp(`${o.stats.msptP95}\\s*ms`)).length).toBeGreaterThan(0);
    // отношение — производное, тоже не литерал
    expect(screen.getAllByText(new RegExp(`${oversellRatio().toFixed(2)}×`)).length).toBeGreaterThan(0);
  });

  it("publishes the provenance a re-run needs: box, kernel, digest-pinned image, seed", () => {
    render(<Page />);
    const m = benchRun.manifest;
    // модель CPU намеренно стоит дважды — в манифесте и в границах применимости
    expect(screen.getAllByText(new RegExp(m.box.cpuModel.slice(0, 20))).length).toBeGreaterThan(0);
    expect(screen.getByText(new RegExp(m.box.kernel))).toBeTruthy();
    expect(screen.getByText(/@sha256:/)).toBeTruthy();
    expect(screen.getByText(new RegExp(`seed ${m.seed}`))).toBeTruthy();
  });

  it("shows the entity counts that prove the load held at all three checkpoints", () => {
    render(<Page />);
    const servers = Object.values(benchRun.manifest.entityCounts).flatMap(s => Object.keys(s));
    for (const s of servers) expect(screen.getByText(s)).toBeTruthy();
  });

  it("keeps the three rejected runs on the page — a method without its failures can't be judged", () => {
    render(<Page />);
    expect(screen.getByText(/didn.t survive review/i)).toBeTruthy();
    expect(screen.getByText(/109 of 300 alive/)).toBeTruthy();
    expect(screen.getByText(/1\.5:1 oversell/)).toBeTruthy();
    expect(screen.getByText(/drained away while being measured/i)).toBeTruthy();
  });

  // Самое опасное место страницы: читатель легко решит, что 3:1 — это то, что
  // делают конкуренты, или что мы продаём ровно один CPU. Обе оговорки обязаны
  // быть на странице, иначе она сама создаёт ложный клейм.
  it("states that the 3:1 arm is ours and not a measurement of any other host", () => {
    render(<Page />);
    expect(screen.getByText(/not a measurement of any other host/i)).toBeTruthy();
  });

  it("states that --cpus=1 is the bench's choice, not the product's quota", () => {
    render(<Page />);
    expect(screen.getByText(/is the bench/i)).toBeTruthy();
    expect(screen.getByText(/quota by RAM tier/i)).toBeTruthy();
  });

  it("links the raw data next to the numbers", () => {
    render(<Page />);
    const a = screen.getByText(/Download result\.json/i).closest("a");
    expect(a?.getAttribute("href")).toBe("/benchmarks/cpu-oversell/data.json");
  });
});

describe("raw data endpoint", () => {
  it("serves the same run the page rendered, as JSON", async () => {
    const res = GET();
    expect(res.headers.get("content-type")).toMatch(/application\/json/);
    expect(await res.json()).toEqual(benchRun);
  });
});

describe("benchmark JSON-LD", () => {
  it("describes a Dataset whose numbers and date come from the run", () => {
    const g = benchmarkJsonLd()["@graph"] as Array<Record<string, unknown>>;
    const ds = g.find(n => n["@type"] === "Dataset") as Record<string, unknown>;
    expect(ds.dateCreated).toBe(benchRun.manifest.capturedAt);
    expect(String(ds.description)).toContain(String(benchRun.manifest.load.count));
    expect(String(ds.description)).toContain(benchRun.manifest.mcVersion);
  });

  it("points at the downloadable file, so a citation can reach the data", () => {
    const g = benchmarkJsonLd()["@graph"] as Array<Record<string, unknown>>;
    const ds = g.find(n => n["@type"] === "Dataset") as Record<string, unknown>;
    const dist = (ds.distribution as Array<Record<string, string>>)[0];
    expect(dist.contentUrl).toBe("https://truetick.gg/benchmarks/cpu-oversell/data.json");
  });

  it("carries no rating or review (rule 5)", () => {
    const s = JSON.stringify(benchmarkJsonLd());
    expect(s).not.toMatch(/aggregateRating|reviewCount|ratingValue/i);
  });
});

describe("/benchmarks index", () => {
  it("renders the run with its capture date", () => {
    render(<Index />);
    expect(screen.getByText(/Measurements, published whole/i)).toBeTruthy();
    expect(screen.getByText(new RegExp(benchRun.manifest.capturedAt.slice(0, 10)))).toBeTruthy();
  });
});

describe("sitemap", () => {
  it("lists both benchmark routes so the asset is discoverable", () => {
    const urls = sitemap().map(e => e.url);
    expect(urls).toContain("https://truetick.gg/benchmarks");
    expect(urls).toContain("https://truetick.gg/benchmarks/cpu-oversell");
  });
});
