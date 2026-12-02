/* ============================================================
   ds-icons.js — canonical TrueTick icon system
   Ported verbatim from web/components/icons/* and BrandMark.tsx
   (truetick-gg/truetick). Pixelarticons base (MIT) + custom.
   All icons: 24×24 grid, shape-rendering: crispEdges, currentColor
   (except IconGrassBlock, which has a fixed grass/dirt palette).
   ============================================================ */
(function () {
  "use strict";

  // path-based icons (fill: currentColor)
  var PATHS = {
    server:     ["M6 7h4v2H6zm0 8h4v2H6zM2 5h2v14H2zm18 0h2v14h-2zM4 19h16v2H4zM4 3h16v2H4zm0 8h16v2H4z"],
    command:    ["M4 2h16v2H4zm0 18h16v2H4zM2 4h2v16H2zm18 0h2v16h-2zM6 16h2v2H6zm2-2h2v2H8zm-2-2h2v2H6z"],
    folder:     ["M4 4h6v2H4zm0 14h16v2H4zM20 8h2v10h-2zM2 6h2v12H2zm8 0h10v2H10z"],
    archive:    ["M3 2h18v2H3zm0 5h18v2H3zM1 4h2v3H1zm20 0h2v3h-2zm-2 5h2v11h-2zM3 9h2v11H3zm2 11h14v2H5zm4-9h6v2H9z"],
    zap:        ["M4 13h8v6h2v2h-2v2h-2v-8H2v-4h2v2Zm12 6h-2v-2h2v2Zm2-2h-2v-2h2v2Zm2-2h-2v-2h2v2Zm-6-6h8v4h-2v-2h-8V5h-2V3h2V1h2v8Zm-8 2H4V9h2v2Zm2-2H6V7h2v2Zm2-2H8V5h2v2Z"],
    coin:       ["M4 4h16v2H4zm0 14h16v2H4zM2 6h2v12H2zm18 0h2v12h-2zM4 8h16v4H4zm2 6h6v2H6z"],
    clock:      ["M6 2h12v2H6zM2 6h2v12H2zm18 0h2v12h-2zm-2-2h2v2h-2zM4 4h2v2H4zm2 18h12v-2H6zm12-2h2v-2h-2zM4 20h2v-2H4zm7-14h2v7h-2zm2 7h2v2h-2zm2 2h2v2h-2z"],
    play:       ["M15 11h-2V9h2zm0 4h-2v-2h2zm-2 2h-2v-2h2zm0-8h-2V7h2zm-2-2H9V5h2zM9 21H7V3h2zm6-8h2v-2h-2zm-6 4h2v2H9z"],
    trash:      ["M18 22H6V20H18V22ZM9 6H15V4H17V6H22V8H20V20H18V8H6V20H4V8H2V6H7V4H9V6ZM15 4H9V2H15V4Z"],
    download:   ["M21 15v4h-2v-4zm-2 4v2H5v-2zM5 15v4H3v-4zm8-12v14h-2V3z","M7 11v2h10v-2zm2 2v2h2v-2zm4 0v2h2v-2z","M15 11v2h2v-2z"],
    upload:     ["M19 21H5v-2h14v2ZM5 19H3v-4h2v4Zm16 0h-2v-4h2v4ZM13 5h2v2h2v2h-4v8h-2V9H7V7h2V5h2V3h2v2Z"],
    reload:     ["M16 4h2v6h-2zm-2-2h2v2h-2zm0 2h2v8h-2zM4 8H2v5h2z","M4 6h16v2H4zm4 14H6v-6h2zm2 2H8v-2h2zm0-2H8v-8h2zm10-4h2v-5h-2z","M20 18H4v-2h16z"],
    check:      ["M10 18H8v-2h2v2Zm-2-2H6v-2h2v2Zm4-2v2h-2v-2h2Zm-6 0H4v-2h2v2Zm8 0h-2v-2h2v2Zm2-2h-2v-2h2v2Zm2-2h-2V8h2v2Zm2-2h-2V6h2v2Z"],
    close:      ["M7 19H5V17H7V19ZM19 19H17V17H19V19ZM9 15V17H7V15H9ZM17 17H15V15H17V17ZM11 15H9V13H11V15ZM15 15H13V13H15V15ZM13 13H11V11H13V13ZM11 11H9V9H11V11ZM15 11H13V9H15V11ZM9 9H7V7H9V9ZM17 9H15V7H17V9ZM7 7H5V5H7V7ZM19 7H17V5H19V7Z"],
    alert:      ["M4 2h16v2H4zm0 18h16v2H4zM20 4h2v16h-2zM2 4h2v16H2zm9 2h2v8h-2zm0 10h2v2h-2z"],
    users:      ["M5 2h6v2H5zm10 0h4v2h-4zM5 10h6v2H5zm10 0h4v2h-4zm4-6h2v6h-2zm-8 0h2v6h-2zM3 4h2v6H3zM0 18h2v4H0zm14 0h2v4h-2zm8 0h2v4h-2zM4 14h8v2H4zm12 0h4v2h-4zM2 16h2v2H2zm10 0h2v2h-2zm8 0h2v2h-2z"],
    sliders:    ["M9 0h6v2H9zm6 24H9v-2h6zM0 15V9h2v6zm24-6v6h-2V9zM9 2h2v4H9zm6 20h-2v-4h2zM2 15v-2h4v2zm20-6v2h-4V9zm-9-7h2v4h-2zm-2 20H9v-4h2zM2 11V9h4v2zm20 2v2h-4v-2zM7 4h2v2H7zm10 0h-2v2h2zm0 16h-2v-2h2zM7 20h2v-2H7zM2 2h5v2H2zm20 0h-5v2h5zm0 20h-5v-2h5zM2 22h5v-2H2z","M2 2h2v5H2zm20 0h-2v5h2zm0 20h-2v-5h2zM2 22h2v-5H2zM4 7h2v2H4zm16 0h-2v2h2zm0 10h-2v-2h2zM4 17h2v-2H4zm6-9h4v2h-4zm0 6h4v2h-4zm-2-4h2v4H8zm6 0h2v4h-2z"],
    trendingUp: ["M4 20h18v2H4zM2 2h2v18H2zm16 11v3h-2v-3zM8 13v3H6v-3zm8-2v2H8v-2zm0 5v2H8v-2zm4-12v3h-2V4zM8 4v3H6V4zm10-2v2H8V2zm0 5v2H8V7z"],
  };

  // custom icons using <rect> children
  var RECTS = {
    pulse: [[2,14,4,2],[6,12,2,2],[8,8,2,4],[10,4,2,4],[12,8,2,6],[14,14,2,4],[16,12,2,2],[18,14,4,2]],
    box:   [[3,4,18,2],[3,6,2,14],[19,6,2,14],[3,18,18,2],[5,9,14,2],[11,4,2,7]],
    pause: [[6,5,4,14],[14,5,4,14]],
  };

  function rectsToPaths(rects) {
    // convert [x,y,w,h] rects to a single path string of M..h..v..h..z boxes
    return rects.map(function (r) {
      var x = r[0], y = r[1], w = r[2], h = r[3];
      return "M" + x + " " + y + "h" + w + "v" + h + "h" + (-w) + "z";
    });
  }

  function svgWrap(inner, size) {
    return '<svg width="' + size + '" height="' + size + '" viewBox="0 0 24 24" ' +
      'fill="currentColor" shape-rendering="crispEdges" aria-hidden="true" ' +
      'style="display:block">' + inner + '</svg>';
  }

  function pathSvg(paths, size) {
    return svgWrap(paths.map(function (d) { return '<path d="' + d + '"/>'; }).join(''), size);
  }

  // grass block — fixed palette, viewBox 0 0 24 24
  function grassBlock(size) {
    return '<svg width="' + size + '" height="' + size + '" viewBox="0 0 24 24" ' +
      'shape-rendering="crispEdges" aria-hidden="true" style="display:block">' +
      '<rect x="2" y="4" width="20" height="6" fill="#6cc24a"/>' +
      '<rect x="2" y="4" width="20" height="2" fill="#8fe35c"/>' +
      '<rect x="2" y="10" width="20" height="10" fill="#7c5331"/>' +
      '<rect x="4" y="10" width="3" height="2" fill="#6cc24a"/>' +
      '<rect x="14" y="10" width="4" height="2" fill="#6cc24a"/>' +
      '<rect x="6" y="14" width="2" height="2" fill="#553720"/>' +
      '<rect x="16" y="15" width="2" height="2" fill="#553720"/></svg>';
  }

  // brand mark — TPS pulse, viewBox 0 0 12 12
  var BRAND_CANONICAL =
    '<rect width="12" height="12" fill="#0b110d"/>' +
    '<rect x="0" y="0" width="12" height="1" fill="#25382c"/>' +
    '<rect x="0" y="11" width="12" height="1" fill="#25382c"/>' +
    '<rect x="0" y="0" width="1" height="12" fill="#25382c"/>' +
    '<rect x="11" y="0" width="1" height="12" fill="#25382c"/>' +
    '<rect x="1" y="7" width="2" height="1" fill="#6cc24a"/>' +
    '<rect x="3" y="6" width="1" height="1" fill="#6cc24a"/>' +
    '<rect x="4" y="4" width="1" height="2" fill="#8fe35c"/>' +
    '<rect x="5" y="2" width="1" height="2" fill="#8fe35c"/>' +
    '<rect x="6" y="4" width="1" height="3" fill="#8fe35c"/>' +
    '<rect x="7" y="7" width="1" height="2" fill="#6cc24a"/>' +
    '<rect x="8" y="6" width="1" height="1" fill="#6cc24a"/>' +
    '<rect x="9" y="7" width="2" height="1" fill="#6cc24a"/>';
  var BRAND_SIMPLIFIED =
    '<rect width="12" height="12" fill="#0b110d"/>' +
    '<rect x="0" y="7" width="3" height="2" fill="#6cc24a"/>' +
    '<rect x="3" y="5" width="2" height="2" fill="#6cc24a"/>' +
    '<rect x="5" y="1" width="2" height="4" fill="#8fe35c"/>' +
    '<rect x="6" y="5" width="2" height="3" fill="#8fe35c"/>' +
    '<rect x="8" y="7" width="4" height="2" fill="#6cc24a"/>';

  function brandSvg(simplified, size) {
    return '<svg width="' + size + '" height="' + size + '" viewBox="0 0 12 12" ' +
      'shape-rendering="crispEdges" aria-hidden="true" style="display:block">' +
      (simplified ? BRAND_SIMPLIFIED : BRAND_CANONICAL) + '</svg>';
  }

  function iconMarkup(name, size) {
    size = size || 24;
    if (name === "grassBlock") return grassBlock(size);
    if (name === "brand") return brandSvg(false, size);
    if (name === "brandSimplified") return brandSvg(true, size);
    if (PATHS[name]) return pathSvg(PATHS[name], size);
    if (RECTS[name]) return pathSvg(rectsToPaths(RECTS[name]), size);
    return "";
  }

  // public: hydrate any [data-icon] element + icon galleries
  function render(root) {
    root = root || document;
    // galleries first (they inject [data-icon] cells)
    root.querySelectorAll("[data-icon-group]").forEach(function (el) {
      if (el.dataset.galleryDone) return;
      var group = window.TTIcons.names[el.dataset.iconGroup] || [];
      el.innerHTML = group.map(function (n) {
        return '<div class="icon-cell">' + iconMarkup(n, 28) +
          '<span class="nm">' + (window.TTIcons.labels[n] || n) + '</span></div>';
      }).join("");
      el.dataset.galleryDone = "1";
    });
    root.querySelectorAll("[data-icon]").forEach(function (el) {
      if (el.dataset.iconDone) return;
      var size = parseInt(el.dataset.iconSize || "24", 10);
      el.innerHTML = iconMarkup(el.dataset.icon, size);
      el.dataset.iconDone = "1";
    });
  }

  window.TTIcons = {
    render: render,
    markup: iconMarkup,
    // names, grouped, for the gallery
    names: {
      action: ["play", "pause", "reload", "trash", "download", "upload", "check", "close"],
      object: ["server", "command", "folder", "archive", "box", "coin", "clock", "users"],
      signal: ["zap", "alert", "trendingUp", "sliders", "pulse"],
      brand:  ["brand", "brandSimplified", "grassBlock"],
    },
    labels: {
      server: "IconServer", command: "IconCommand", folder: "IconFolder", archive: "IconArchive",
      zap: "IconZap", coin: "IconCoin", clock: "IconClock", play: "IconPlay", trash: "IconTrash",
      download: "IconDownload", upload: "IconUpload", reload: "IconReload", check: "IconCheck",
      close: "IconClose", alert: "IconAlert", users: "IconUsers", sliders: "IconSliders",
      trendingUp: "IconTrendingUp", pulse: "IconPulse", box: "IconBox", pause: "IconPause",
      brand: "BrandMark", brandSimplified: "BrandMark · simplified", grassBlock: "IconGrassBlock",
    }
  };

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", function () { render(); });
  else render();
})();
