"use client";
import { RECIPES, type RecipeId } from "@/lib/recipes";

// The recipe book above the crafting table (spec 2026-09-22 §5.5): a recipe
// lays its items into the slots; any slot can still be changed afterwards.
export function RecipeBook({ active, onPick }: { active: { id: RecipeId; modified: boolean } | null; onPick: (id: RecipeId) => void }) {
  const current = RECIPES.find(r => r.id === active?.id);
  return (
    <div style={{ display: "grid", gap: 6 }}>
      <div className="craft-recipes" role="group" aria-label="Recipes">
        <span className="mono craft-recipes-label">Recipes</span>
        {RECIPES.map(r => {
          const on = active?.id === r.id;
          return (
            <button key={r.id} type="button" className={`preset${on ? " on" : ""}`} aria-pressed={on} title={r.blurb} onClick={() => onPick(r.id)}>
              {r.name}{on && active?.modified ? <span className="craft-mod"> · modified</span> : null}
            </button>
          );
        })}
      </div>
      <p className="field-hint" style={{ margin: 0 }}>
        {current ? current.blurb : "Pick a recipe to fill the table, or fill the slots yourself."}
      </p>
    </div>
  );
}
