import { benchRun } from "@/lib/bench";

// Постоянная ссылка на сырой результат прогона. Цитирующему нужен файл, а не
// пересказ: страница и этот эндпоинт читают ОДИН объект, поэтому скачанный
// JSON не может разойтись с таблицей, которую человек видел.
//
// Данные статичны (закоммиченный keeper-прогон), поэтому кэшируем надолго и
// отдаём как вложение с осмысленным именем.
export const dynamic = "force-static";

export function GET() {
  return new Response(JSON.stringify(benchRun, null, 2) + "\n", {
    headers: {
      "content-type": "application/json; charset=utf-8",
      "cache-control": "public, max-age=3600",
      "content-disposition": 'inline; filename="truetick-cpu-oversell.json"',
      "x-content-type-options": "nosniff",
      "access-control-allow-origin": "*",
    },
  });
}
