/* Tree Client theme palette.
   One colour drives the whole interface. Works as a browser global (loaded
   before the first frame so the launcher never flashes the default colour) and
   as a CommonJS module (the main process needs the canvas colour for the
   window background before any page exists).

   The accent is the picked colour itself, moved only as far as legibility
   demands. The surface ladder is fixed and takes just the hue plus a fraction
   of the saturation, so a loud colour tints the launcher without turning it
   into a poster. */
(function (global) {
  'use strict';

  const DEFAULT = '#79da9f';

  /* Chroma M3 Expressive seeds (dark primaries). Each preset resolves to its
     exact shipped token set in PALETTE_TOKENS below; any other hex a user
     stored or types falls through to the derived palette. */
  const PRESETS = [
    { name: 'iris', hex: '#c9bfff' },
    { name: 'tangerine', hex: '#ffb596' },
    { name: 'emerald', hex: '#79da9f' },
    { name: 'rose', hex: '#ffb0ce' },
  ];

  function clamp(v, lo, hi) { return Math.max(lo, Math.min(hi, v)); }

  /* '#abc', 'abc', '#aabbcc' -> '#aabbcc' or '' */
  function normHex(input) {
    let s = String(input || '').trim().toLowerCase();
    if (s.charAt(0) !== '#') s = '#' + s;
    if (/^#[0-9a-f]{3}$/.test(s)) s = '#' + s.slice(1).split('').map((c) => c + c).join('');
    return /^#[0-9a-f]{6}$/.test(s) ? s : '';
  }

  function hexToRgb(hex) {
    const h = normHex(hex);
    if (!h) return null;
    return { r: parseInt(h.slice(1, 3), 16), g: parseInt(h.slice(3, 5), 16), b: parseInt(h.slice(5, 7), 16) };
  }

  function rgbToHex(r, g, b) {
    const to = (v) => clamp(Math.round(v), 0, 255).toString(16).padStart(2, '0');
    return '#' + to(r) + to(g) + to(b);
  }

  function rgbToHsl(r, g, b) {
    const rr = r / 255, gg = g / 255, bb = b / 255;
    const max = Math.max(rr, gg, bb), min = Math.min(rr, gg, bb);
    const l = (max + min) / 2;
    let h = 0, s = 0;
    if (max !== min) {
      const d = max - min;
      s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
      if (max === rr) h = (gg - bb) / d + (gg < bb ? 6 : 0);
      else if (max === gg) h = (bb - rr) / d + 2;
      else h = (rr - gg) / d + 4;
      h *= 60;
    }
    return { h: h, s: s * 100, l: l * 100 };
  }

  function hslToRgb(h, s, l) {
    const hh = ((h % 360) + 360) % 360;
    const ss = clamp(s, 0, 100) / 100;
    const ll = clamp(l, 0, 100) / 100;
    const c = (1 - Math.abs(2 * ll - 1)) * ss;
    const x = c * (1 - Math.abs(((hh / 60) % 2) - 1));
    const m = ll - c / 2;
    let rgb;
    if (hh < 60) rgb = [c, x, 0];
    else if (hh < 120) rgb = [x, c, 0];
    else if (hh < 180) rgb = [0, c, x];
    else if (hh < 240) rgb = [0, x, c];
    else if (hh < 300) rgb = [x, 0, c];
    else rgb = [c, 0, x];
    return { r: (rgb[0] + m) * 255, g: (rgb[1] + m) * 255, b: (rgb[2] + m) * 255 };
  }

  function hsl(h, s, l) {
    const c = hslToRgb(h, s, l);
    return {
      hex: rgbToHex(c.r, c.g, c.b),
      rgb: Math.round(c.r) + ' ' + Math.round(c.g) + ' ' + Math.round(c.b),
    };
  }

  function relLuminance(hex) {
    const c = hexToRgb(hex);
    if (!c) return 1;
    const lin = (v) => {
      const s = v / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * lin(c.r) + 0.7152 * lin(c.g) + 0.0722 * lin(c.b);
  }

  function contrastRatio(a, b) {
    const la = relLuminance(a), lb = relLuminance(b);
    return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
  }

  /* Chroma M3 Expressive dark palettes, kept literal so each shipped look
     is byte-for-byte the source scheme. Launcher tokens map onto the M3
     roles: canvas=lowest, panel=surface, panel-2=container, panel-3=high,
     panel-4=highest, line=outline-variant, line-strong=outline,
     accent=primary, accent-strong=light-mode primary (deep shade),
     accent-press=primary-container, accent-ink=on-primary. */
  const PALETTE_TOKENS = {
    '#c9bfff': {
      '--canvas': '#0e0d12',
      '--panel': '#141318',
      '--panel-2': '#201f25',
      '--panel-3': '#2b292f',
      '--panel-4': '#36343a',
      '--line': '#48454e',
      '--line-soft': '#201f25',
      '--line-strong': '#938f99',
      '--text': '#e6e1e9',
      '--text-2': '#cac4cf',
      '--text-3': '#938f99',
      '--accent': '#c9bfff',
      '--accent-rgb': '201 191 255',
      '--accent-strong': '#5b43d6',
      '--accent-press': '#4327bd',
      '--accent-dim': 'rgb(201 191 255 / 0.11)',
      '--accent-line': 'rgb(201 191 255 / 0.36)',
      '--accent-ink': '#2d009d',
      '--md-primary': '#c9bfff',
      '--md-on-primary': '#2d009d',
      '--md-primary-container': '#4327bd',
      '--md-on-primary-container': '#e5deff',
      '--md-secondary': '#c8c3dc',
      '--md-on-secondary': '#302d41',
      '--md-secondary-container': '#474459',
      '--md-on-secondary-container': '#e4dff9',
      '--md-tertiary': '#ffb1c8',
      '--md-on-tertiary': '#65002d',
      '--md-tertiary-container': '#900d43',
      '--md-on-tertiary-container': '#ffd9e2',
      '--md-surface': '#141318',
      '--md-surface-container-lowest': '#0e0d12',
      '--md-surface-container-low': '#1c1b20',
      '--md-surface-container': '#201f25',
      '--md-surface-container-high': '#2b292f',
      '--md-surface-container-highest': '#36343a',
      '--md-on-surface': '#e6e1e9',
      '--md-on-surface-variant': '#cac4cf',
      '--md-outline': '#938f99',
      '--md-outline-variant': '#48454e',
      '--md-inverse-surface': '#e6e1e9',
      '--md-inverse-on-surface': '#313036',
    },
    '#ffb596': {
      '--canvas': '#140c09',
      '--panel': '#1a110e',
      '--panel-2': '#271d1a',
      '--panel-3': '#322824',
      '--panel-4': '#3d322e',
      '--line': '#53433e',
      '--line-soft': '#271d1a',
      '--line-strong': '#a08d86',
      '--text': '#f1dfd9',
      '--text-2': '#d8c2ba',
      '--text-3': '#a08d86',
      '--accent': '#ffb596',
      '--accent-rgb': '255 181 150',
      '--accent-strong': '#b53d00',
      '--accent-press': '#8b2d00',
      '--accent-dim': 'rgb(255 181 150 / 0.11)',
      '--accent-line': 'rgb(255 181 150 / 0.36)',
      '--accent-ink': '#621d00',
      '--md-primary': '#ffb596',
      '--md-on-primary': '#621d00',
      '--md-primary-container': '#8b2d00',
      '--md-on-primary-container': '#ffdbcc',
      '--md-secondary': '#e7bdb0',
      '--md-on-secondary': '#442a20',
      '--md-secondary-container': '#5d4035',
      '--md-on-secondary-container': '#ffdbcc',
      '--md-tertiary': '#80d5d4',
      '--md-on-tertiary': '#003737',
      '--md-tertiary-container': '#004f4f',
      '--md-on-tertiary-container': '#9cf1f0',
      '--md-surface': '#1a110e',
      '--md-surface-container-lowest': '#140c09',
      '--md-surface-container-low': '#231916',
      '--md-surface-container': '#271d1a',
      '--md-surface-container-high': '#322824',
      '--md-surface-container-highest': '#3d322e',
      '--md-on-surface': '#f1dfd9',
      '--md-on-surface-variant': '#d8c2ba',
      '--md-outline': '#a08d86',
      '--md-outline-variant': '#53433e',
      '--md-inverse-surface': '#f1dfd9',
      '--md-inverse-on-surface': '#392e2a',
    },
    '#79da9f': {
      '--canvas': '#0a0f0c',
      '--panel': '#0f1511',
      '--panel-2': '#1b211d',
      '--panel-3': '#252b27',
      '--panel-4': '#303632',
      '--line': '#404942',
      '--line-soft': '#1b211d',
      '--line-strong': '#8a938b',
      '--text': '#dee4de',
      '--text-2': '#c0c9c0',
      '--text-3': '#8a938b',
      '--accent': '#79da9f',
      '--accent-rgb': '121 218 159',
      '--accent-strong': '#006d40',
      '--accent-press': '#00522e',
      '--accent-dim': 'rgb(121 218 159 / 0.11)',
      '--accent-line': 'rgb(121 218 159 / 0.36)',
      '--accent-ink': '#00391e',
      '--md-primary': '#79da9f',
      '--md-on-primary': '#00391e',
      '--md-primary-container': '#00522e',
      '--md-on-primary-container': '#95f7bd',
      '--md-secondary': '#b5ccba',
      '--md-on-secondary': '#203528',
      '--md-secondary-container': '#364b3d',
      '--md-on-secondary-container': '#d0e8d5',
      '--md-tertiary': '#d5bbff',
      '--md-on-tertiary': '#3c1c70',
      '--md-tertiary-container': '#533588',
      '--md-on-tertiary-container': '#ecdcff',
      '--md-surface': '#0f1511',
      '--md-surface-container-lowest': '#0a0f0c',
      '--md-surface-container-low': '#171d19',
      '--md-surface-container': '#1b211d',
      '--md-surface-container-high': '#252b27',
      '--md-surface-container-highest': '#303632',
      '--md-on-surface': '#dee4de',
      '--md-on-surface-variant': '#c0c9c0',
      '--md-outline': '#8a938b',
      '--md-outline-variant': '#404942',
      '--md-inverse-surface': '#dee4de',
      '--md-inverse-on-surface': '#2c322d',
    },
    '#ffb0ce': {
      '--canvas': '#140c0e',
      '--panel': '#191114',
      '--panel-2': '#261d20',
      '--panel-3': '#31272a',
      '--panel-4': '#3c3235',
      '--line': '#514347',
      '--line-soft': '#261d20',
      '--line-strong': '#9e8c91',
      '--text': '#efe0e4',
      '--text-2': '#d5c2c7',
      '--text-3': '#9e8c91',
      '--accent': '#ffb0ce',
      '--accent-rgb': '255 176 206',
      '--accent-strong': '#a32864',
      '--accent-press': '#860d4c',
      '--accent-dim': 'rgb(255 176 206 / 0.11)',
      '--accent-line': 'rgb(255 176 206 / 0.36)',
      '--accent-ink': '#630037',
      '--md-primary': '#ffb0ce',
      '--md-on-primary': '#630037',
      '--md-primary-container': '#860d4c',
      '--md-on-primary-container': '#ffd9e5',
      '--md-secondary': '#e3bdc9',
      '--md-on-secondary': '#422933',
      '--md-secondary-container': '#5b3f49',
      '--md-on-secondary-container': '#ffd9e4',
      '--md-tertiary': '#f8bd3b',
      '--md-on-tertiary': '#422c00',
      '--md-tertiary-container': '#5f4100',
      '--md-on-tertiary-container': '#ffdf9e',
      '--md-surface': '#191114',
      '--md-surface-container-lowest': '#140c0e',
      '--md-surface-container-low': '#22191c',
      '--md-surface-container': '#261d20',
      '--md-surface-container-high': '#31272a',
      '--md-surface-container-highest': '#3c3235',
      '--md-on-surface': '#efe0e4',
      '--md-on-surface-variant': '#d5c2c7',
      '--md-outline': '#9e8c91',
      '--md-outline-variant': '#514347',
      '--md-inverse-surface': '#efe0e4',
      '--md-inverse-on-surface': '#372e31',
    },
  };
  const BASE_TOKENS = PALETTE_TOKENS['#79da9f'];

  /* Text sitting on an accent-filled button: whichever of a near-black or
     near-white ink measures the better contrast, so no picked colour can
     produce a label nobody can read. */
  function inkFor(hue, accentHex) {
    const dark = hsl(hue, 58, 6).hex;
    const light = hsl(hue, 22, 96).hex;
    return contrastRatio(dark, accentHex) >= contrastRatio(light, accentHex) ? dark : light;
  }

  function legible(hue, sat, l, canvasHex) {
    const c = hsl(hue, sat, l).hex;
    return contrastRatio(c, canvasHex) >= 4.5 && contrastRatio(c, inkFor(hue, c)) >= 4.5;
  }

  /* The pick is kept exactly as it is whenever it is already usable; otherwise
     only the lightness moves, and only as far as it has to. Darkening a colour
     to "calm" it would make the launcher look unlike what was picked, which is
     the whole point of the picker. */
  function usableLightness(hue, sat, l, canvasHex) {
    // brighter always helps: both constraints grow with the accent's luminance
    for (let cand = clamp(Math.round(l), 0, 94); cand <= 94; cand++) {
      if (legible(hue, sat, cand, canvasHex)) return cand;
    }
    return 94;
  }

  function accentFor(hex, hue, sat, srcL, canvasHex, achromatic) {
    if (achromatic) return hsl(hue, sat, 74).hex;
    if (contrastRatio(hex, canvasHex) >= 4.5 && contrastRatio(hex, inkFor(hue, hex)) >= 4.5) return hex;
    return hsl(hue, sat, usableLightness(hue, sat, srcL, canvasHex)).hex;
  }

  /* One colour -> every token the interface reads. */
  function palette(input) {
    const hex = normHex(input) || DEFAULT;
    if (PALETTE_TOKENS[hex]) return Object.assign({}, PALETTE_TOKENS[hex]);
    const rgb = hexToRgb(hex);
    const src = rgbToHsl(rgb.r, rgb.g, rgb.b);
    /* A grey, white or black pick carries no hue, so inventing one would make
       "pick grey" come out pink. Those picks become a neutral accent instead. */
    const achromatic = src.s < 10;
    const hue = achromatic ? 205 : src.h;
    const accentSat = achromatic ? 14 : clamp(src.s, 18, 96);
    // the surfaces take the hue but only a fraction of the noise
    const surfaceSat = achromatic ? 8 : clamp(src.s * 0.34, 6, 26);
    const textSat = achromatic ? 5 : clamp(src.s * 0.16, 3, 12);
    const canvas = hsl(hue, surfaceSat + 2, 5);
    /* The pick is used EXACTLY as chosen — the user's colour is the accent,
       byte for byte. Only surfaces derive from its hue; ink picks dark/light
       by contrast. (The old legibility pass silently shifted lightness and
       forced a hue for greys, so the applied colour never matched the pick.) */
    const accentHex = hex;
    const accentRgb = hexToRgb(accentHex);
    const accent = {
      hex: accentHex,
      rgb: accentRgb.r + ' ' + accentRgb.g + ' ' + accentRgb.b,
    };
    return {
      '--canvas': canvas.hex,
      '--panel': hsl(hue, surfaceSat + 1, 7.6).hex,
      '--panel-2': hsl(hue, surfaceSat, 10.2).hex,
      '--panel-3': hsl(hue, surfaceSat - 1, 12.9).hex,
      '--panel-4': hsl(hue, surfaceSat - 2, 15.7).hex,
      '--line': hsl(hue, surfaceSat - 2, 17.6).hex,
      '--line-soft': hsl(hue, surfaceSat - 1, 12.9).hex,
      '--line-strong': hsl(hue, surfaceSat - 4, 24.3).hex,
      '--text': hsl(hue, textSat, 94.5).hex,
      '--text-2': hsl(hue, textSat + 1, 66.6).hex,
      '--text-3': hsl(hue, textSat + 2, 48.6).hex,
      '--accent': accent.hex,
      '--accent-rgb': accent.rgb,
      '--accent-strong': hsl(hue, accentSat, Math.max(hslOf(accentHex).l - 9, 34)).hex,
      '--accent-press': hsl(hue, accentSat, Math.max(hslOf(accentHex).l - 16, 28)).hex,
      '--accent-dim': 'rgb(' + accent.rgb + ' / 0.11)',
      '--accent-line': 'rgb(' + accent.rgb + ' / 0.36)',
      '--accent-ink': inkFor(hue, accent.hex),
      /* --md-* roles derived alongside, so Chroma components (slider,
         switch, checkbox, progress, wave) follow THIS palette instead of
         leaking the stylesheet's default iris tokens. */
      '--md-primary': accent.hex,
      '--md-on-primary': inkFor(hue, accent.hex),
      '--md-primary-container': hsl(hue, accentSat, 30).hex,
      '--md-on-primary-container': hsl(hue, accentSat, 88).hex,
      '--md-secondary': hsl(hue, Math.max(surfaceSat, 8), 68).hex,
      '--md-on-secondary': inkFor(hue, hsl(hue, Math.max(surfaceSat, 8), 68).hex),
      '--md-secondary-container': hsl(hue, surfaceSat, 26).hex,
      '--md-on-secondary-container': hsl(hue, textSat + 1, 86).hex,
      '--md-tertiary': hsl(hue + 55, accentSat, 72).hex,
      '--md-on-tertiary': inkFor(hue + 55, hsl(hue + 55, accentSat, 72).hex),
      '--md-tertiary-container': hsl(hue + 55, accentSat, 30).hex,
      '--md-on-tertiary-container': hsl(hue + 55, accentSat, 88).hex,
      '--md-surface': hsl(hue, surfaceSat + 1, 7.6).hex,
      '--md-surface-container-lowest': canvas.hex,
      '--md-surface-container-low': hsl(hue, surfaceSat, 10.2).hex,
      '--md-surface-container': hsl(hue, surfaceSat - 1, 12.9).hex,
      '--md-surface-container-high': hsl(hue, surfaceSat - 2, 15.7).hex,
      '--md-surface-container-highest': hsl(hue, surfaceSat - 2, 19).hex,
      '--md-on-surface': hsl(hue, textSat, 94.5).hex,
      '--md-on-surface-variant': hsl(hue, textSat + 1, 66.6).hex,
      '--md-outline': hsl(hue, surfaceSat - 4, 24.3).hex,
      '--md-outline-variant': hsl(hue, surfaceSat - 2, 17.6).hex,
      '--md-inverse-surface': hsl(hue, textSat, 94.5).hex,
      '--md-inverse-on-surface': canvas.hex,
    };
  }

  function hslOf(hex) {
    const c = hexToRgb(hex);
    if (!c) return { h: 0, s: 0, l: 0 };
    return rgbToHsl(c.r, c.g, c.b);
  }

  function nameFor(input) {
    const hex = normHex(input);
    const hit = PRESETS.find((p) => p.hex === hex);
    return hit ? hit.name : 'custom';
  }

  /* Paint the document. Returns the normalised colour that was applied. */
  function apply(input, root) {
    const hex = normHex(input) || DEFAULT;
    const vars = palette(hex);
    const el = root || (typeof document !== 'undefined' ? document.documentElement : null);
    if (el) {
      for (const key of Object.keys(vars)) el.style.setProperty(key, vars[key]);
    }
    return hex;
  }

  const api = {
    DEFAULT: DEFAULT,
    PRESETS: PRESETS,
    normHex: normHex,
    palette: palette,
    nameFor: nameFor,
    apply: apply,
    relLuminance: relLuminance,
    hslOf: hslOf,
    contrastRatio: contrastRatio,
  };

  global.TCTheme = api;
  if (typeof module !== 'undefined' && module.exports) module.exports = api;

  /* Paint before the first frame. The boot splash is already on screen by the
     time renderer.js runs, and the page's CSP forbids inline scripts, so this
     file is loaded in <head> and themes the document as soon as it exists. */
  if (typeof window !== 'undefined' && typeof document !== 'undefined') {
    try {
      apply(window.localStorage.getItem('tc-theme') || DEFAULT);
    } catch (_) {}
  }
})(typeof window !== 'undefined' ? window : globalThis);
