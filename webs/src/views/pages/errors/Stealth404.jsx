import { useEffect, useRef } from 'react';

const MONO_FONT = 'ui-monospace, "SF Mono", "JetBrains Mono", Menlo, Consolas, monospace';
const FOUR_PATH =
  'M 64 12 L 12 92 L 12 102 L 62 102 L 62 130 L 73 130 L 73 102 L 90 102 L 90 92 L 73 92 L 73 12 Z M 62 31 L 62 92 L 23 92 Z';

const VIEWPORT_STYLE = {
  position: 'fixed',
  inset: 0,
  width: '100%',
  height: '100dvh',
  minHeight: '100vh',
  margin: 0,
  padding: 0,
  overflow: 'hidden',
  backgroundColor: '#040507',
  userSelect: 'none',
  WebkitUserSelect: 'none',
  cursor: 'crosshair',
  boxSizing: 'border-box',
  WebkitFontSmoothing: 'antialiased',
  MozOsxFontSmoothing: 'grayscale'
};

const CANVAS_STYLE = {
  position: 'fixed',
  inset: 0,
  width: '100%',
  height: '100%',
  display: 'block',
  zIndex: 1,
  pointerEvents: 'none'
};

const STAGE_STYLE = {
  position: 'fixed',
  top: '48%',
  left: '50%',
  transform: 'translate(-50%, -50%)',
  zIndex: 2,
  pointerEvents: 'none',
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center'
};

const MONOLITH_ROW_STYLE = {
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'center',
  gap: 'clamp(18px, 2.8vw, 40px)'
};

const NUMERAL_SVG_STYLE = {
  width: 'clamp(72px, 9.4vw, 120px)',
  height: 'clamp(101px, 13.2vw, 168px)',
  display: 'block',
  flexShrink: 0,
  overflow: 'visible',
  opacity: 0.76,
  filter: 'none',
  willChange: 'opacity'
};

const ECLIPSE_SPACER_STYLE = {
  width: 'clamp(104px, 13.6vw, 172px)',
  height: 'clamp(104px, 13.6vw, 172px)',
  flexShrink: 0
};

const CAPTION_WRAP_STYLE = {
  position: 'absolute',
  top: 'calc(100% + 44px)',
  left: '50%',
  transform: 'translateX(-50%)',
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center',
  gap: '14px',
  pointerEvents: 'none'
};

const CAPTION_HAIRLINE_STYLE = {
  width: '44px',
  height: '1px',
  background: 'linear-gradient(90deg, transparent, rgba(255,255,255,0.20), transparent)'
};

const CAPTION_TEXT_STYLE = {
  fontFamily: MONO_FONT,
  fontSize: '10px',
  fontWeight: 400,
  letterSpacing: '0.52em',
  paddingLeft: '0.52em',
  color: 'rgba(222, 230, 245, 0.44)',
  lineHeight: 1,
  whiteSpace: 'nowrap'
};

const PERIMETER_STYLE = {
  position: 'fixed',
  inset: 'clamp(16px, 2.4vw, 28px)',
  border: '1px solid rgba(255,255,255,0.038)',
  pointerEvents: 'none',
  zIndex: 3,
  boxSizing: 'border-box'
};

const CROSSHAIR_POSITIONS = [
  { key: 'tl', top: '-4.5px', left: '-4.5px' },
  { key: 'tr', top: '-4.5px', right: '-4.5px' },
  { key: 'bl', bottom: '-4.5px', left: '-4.5px' },
  { key: 'br', bottom: '-4.5px', right: '-4.5px' }
];

const TELEMETRY_TL_STYLE = {
  position: 'absolute',
  top: '14px',
  left: '16px',
  fontFamily: MONO_FONT,
  fontSize: '10px',
  fontWeight: 400,
  letterSpacing: '0.34em',
  color: 'rgba(226,232,244,0.26)',
  lineHeight: 1,
  whiteSpace: 'nowrap'
};

const TELEMETRY_TR_STYLE = {
  position: 'absolute',
  top: '14px',
  right: '16px',
  display: 'flex',
  alignItems: 'center',
  gap: '8px',
  fontFamily: MONO_FONT,
  fontSize: '10px',
  fontWeight: 400,
  letterSpacing: '0.24em',
  color: 'rgba(226,232,244,0.26)',
  lineHeight: 1,
  whiteSpace: 'nowrap'
};

const HOLLOW_DOT_STYLE = {
  width: '5px',
  height: '5px',
  borderRadius: '50%',
  border: '1px solid rgba(226,232,244,0.28)',
  boxSizing: 'border-box',
  flexShrink: 0
};

const SCALE_TICKS_WRAP_STYLE = {
  position: 'absolute',
  bottom: '14px',
  left: '16px',
  display: 'flex',
  alignItems: 'flex-end',
  gap: '5px'
};

const TELEMETRY_BR_STYLE = {
  position: 'absolute',
  bottom: '14px',
  right: '16px',
  fontFamily: MONO_FONT,
  fontSize: '10px',
  fontWeight: 400,
  letterSpacing: '0.2em',
  color: 'rgba(226,232,244,0.20)',
  fontVariantNumeric: 'tabular-nums',
  lineHeight: 1,
  whiteSpace: 'nowrap'
};

const GRAIN_SVG_STYLE = {
  position: 'fixed',
  inset: 0,
  width: '100%',
  height: '100%',
  pointerEvents: 'none',
  opacity: 0.038,
  zIndex: 4
};

const TAU = Math.PI * 2;
const PARTICLE_COUNT = 240;
const REPULSION_RADIUS = 175;
const REPULSION_RADIUS_SQ = REPULSION_RADIUS * REPULSION_RADIUS;
const IDLE_TIMEOUT_MS = 3500;
const IDLE_DRIFT_RAD_PER_SEC = 0.18;
const PULSE_DURATION_MS = 750;
const PULSE_MAX_EXPANSION = 140;

function createParticles() {
  const particles = [];
  for (let i = 0; i < PARTICLE_COUNT; i += 1) {
    const u = (i + 0.5) / PARTICLE_COUNT;
    const a = (i * 2.399963229728653) % TAU;
    const seedA = Math.sin(i * 12.9898 + 78.233) * 43758.5453;
    const rA = seedA - Math.floor(seedA);
    const seedB = Math.sin(i * 39.3467 + 11.135) * 24634.6345;
    const rB = seedB - Math.floor(seedB);

    let s;
    let al;
    let halo;
    if (rA < 0.72) {
      s = 0.95 + rA * 0.65;
      al = 0.3 + rB * 0.26;
      halo = false;
    } else if (rA < 0.92) {
      s = 1.45 + (rA - 0.72) * 2.5;
      al = 0.55 + rB * 0.25;
      halo = true;
    } else {
      s = 2.0 + (rA - 0.92) * 6.0;
      al = 0.76 + rB * 0.18;
      halo = true;
    }

    const w = (0.018 + (1 - u) * 0.048) * (i % 5 === 0 ? -0.65 : 1);

    particles.push({
      u,
      a,
      w,
      s,
      al,
      halo,
      ph: rB * TAU,
      ox: 0,
      oy: 0,
      vx: 0,
      vy: 0
    });
  }
  return particles;
}

export default function Stealth404() {
  const canvasRef = useRef(null);
  const spacerRef = useRef(null);
  const readoutRef = useRef(null);
  const leftFourRef = useRef(null);
  const rightFourRef = useRef(null);

  useEffect(() => {
    const previousTitle = document.title;
    document.title = '404';
    return () => {
      document.title = previousTitle;
    };
  }, []);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return undefined;
    const ctx = canvas.getContext('2d', { alpha: true });
    if (!ctx) return undefined;

    const reducedMotionQuery = window.matchMedia ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;
    let reducedMotion = Boolean(reducedMotionQuery?.matches);

    let vw = window.innerWidth;
    let vh = window.innerHeight;
    let cx = vw * 0.5;
    let cy = vh * 0.48;
    let radius = Math.max(48, Math.min(80, vw * 0.064));

    let lightAngle = -Math.PI * 0.25;
    let pointerX = -9999;
    let pointerY = -9999;
    let pointerActive = false;
    let lastPointerMove = -1e9;
    let lastReadout = '—';
    let lastLeftKey = '';
    let lastRightKey = '';

    const particles = createParticles();
    const pulses = [];

    const setReadout = (text) => {
      if (readoutRef.current && text !== lastReadout) {
        lastReadout = text;
        readoutRef.current.textContent = text;
      }
    };

    const updateLayout = () => {
      vw = window.innerWidth;
      vh = window.innerHeight;
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      canvas.width = Math.max(1, Math.round(vw * dpr));
      canvas.height = Math.max(1, Math.round(vh * dpr));
      canvas.style.width = `${vw}px`;
      canvas.style.height = `${vh}px`;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

      radius = Math.max(48, Math.min(80, vw * 0.064));
      if (spacerRef.current) {
        const rect = spacerRef.current.getBoundingClientRect();
        if (rect.width > 0 && rect.height > 0) {
          cx = rect.left + rect.width * 0.5;
          cy = rect.top + rect.height * 0.5;
          return;
        }
      }
      cx = vw * 0.5;
      cy = vh * 0.48;
    };

    const drawScene = (now, dtSec) => {
      ctx.clearRect(0, 0, vw, vh);

      const isDeflecting = pointerActive && now - lastPointerMove <= IDLE_TIMEOUT_MS;
      if (dtSec > 0) {
        if (isDeflecting) {
          const targetAngle = Math.atan2(cy - pointerY, cx - pointerX);
          const diff = Math.atan2(Math.sin(targetAngle - lightAngle), Math.cos(targetAngle - lightAngle));
          lightAngle += diff * (1 - Math.exp(-7.5 * dtSec));
          const deg = ((((lightAngle * 180) / Math.PI) % 360) + 360) % 360;
          setReadout(`${deg.toFixed(1)}°`);
        } else {
          lightAngle += IDLE_DRIFT_RAD_PER_SEC * dtSec;
          setReadout('—');
        }
      } else {
        setReadout('—');
      }

      const cA = Math.cos(lightAngle);
      const sA = Math.sin(lightAngle);

      // Subtle opacity-only eclipse rim-light coupling onto half-stealth 4 numerals (no drop-shadow)
      const leftBoost = Math.max(0, -cA);
      const rightBoost = Math.max(0, cA);
      if (leftFourRef.current) {
        const leftKey = leftBoost.toFixed(2);
        if (leftKey !== lastLeftKey) {
          lastLeftKey = leftKey;
          leftFourRef.current.style.opacity = (0.64 + 0.26 * leftBoost).toFixed(3);
        }
      }
      if (rightFourRef.current) {
        const rightKey = rightBoost.toFixed(2);
        if (rightKey !== lastRightKey) {
          lastRightKey = rightKey;
          rightFourRef.current.style.opacity = (0.64 + 0.26 * rightBoost).toFixed(3);
        }
      }

      // 1. Subtle directional ambient field (dithered by SVG film-grain overlay)
      const amb = ctx.createRadialGradient(cx + cA * radius * 0.22, cy + sA * radius * 0.22, radius * 0.65, cx, cy, radius * 3.8);
      amb.addColorStop(0, 'rgba(196,214,244,0.036)');
      amb.addColorStop(0.55, 'rgba(150,174,212,0.012)');
      amb.addColorStop(1, 'rgba(4,5,7,0)');
      ctx.fillStyle = amb;
      ctx.fillRect(0, 0, vw, vh);

      // 2. Full-viewport orbital stardust & tactile cursor magnetic repulsion field
      const minOrbit = radius * 1.07;
      const minOrbitSq = minOrbit * minOrbit;
      const maxR = Math.max(radius * 5.2, Math.hypot(vw, vh) * 0.54);
      const radialSpan = maxR - radius * 1.14;

      for (let i = 0; i < particles.length; i += 1) {
        const p = particles[i];
        if (dtSec > 0) p.a += p.w * dtSec;

        const baseR = radius * 1.14 + Math.pow(p.u, 1.18) * radialSpan;
        const homeX = cx + Math.cos(p.a) * baseR;
        const homeY = cy + Math.sin(p.a) * baseR;
        let px = homeX + p.ox;
        let py = homeY + p.oy;
        let repK = 0;

        if (dtSec > 0) {
          let ax = -14 * p.ox - 6.5 * p.vx;
          let ay = -14 * p.oy - 6.5 * p.vy;

          if (pointerActive) {
            const dx = px - pointerX;
            const dy = py - pointerY;
            const d2 = dx * dx + dy * dy;
            if (d2 < REPULSION_RADIUS_SQ) {
              const dist = Math.sqrt(d2);
              repK = (REPULSION_RADIUS - dist) / REPULSION_RADIUS;
              const ac = repK * repK * 3400;
              const nx = dist > 0.001 ? dx / dist : Math.cos(p.a);
              const ny = dist > 0.001 ? dy / dist : Math.sin(p.a);
              ax += nx * ac;
              ay += ny * ac;
            }
          }

          p.vx += ax * dtSec;
          p.vy += ay * dtSec;
          p.ox += p.vx * dtSec;
          p.oy += p.vy * dtSec;
          px = homeX + p.ox;
          py = homeY + p.oy;

          const ex = px - cx;
          const ey = py - cy;
          const e2 = ex * ex + ey * ey;
          if (e2 < minOrbitSq && e2 > 0.001) {
            const ed = Math.sqrt(e2);
            px = cx + (ex / ed) * minOrbit;
            py = cy + (ey / ed) * minOrbit;
            p.ox = px - homeX;
            p.oy = py - homeY;
          }
        }

        const speed = Math.hypot(p.vx, p.vy);
        const repBoost = Math.min(1, Math.max(repK * 0.85, speed / 180));
        const tw = dtSec > 0 ? 0.84 + 0.16 * Math.sin(now * 0.0018 + p.ph) : 1;
        const lit = 0.78 + 0.3 * Math.max(0, Math.cos(Math.atan2(py - cy, px - cx) - lightAngle));
        const finalAlpha = Math.min(0.96, p.al * tw * lit + repBoost * 0.45);

        if (repBoost > 0.12 && speed > 18) {
          ctx.beginPath();
          ctx.moveTo(px, py);
          ctx.lineTo(px - p.vx * 0.032, py - p.vy * 0.032);
          ctx.lineWidth = 1;
          ctx.strokeStyle = `rgba(220, 236, 255, ${(repBoost * 0.38).toFixed(3)})`;
          ctx.stroke();
        }

        if (p.halo || repK > 0.08) {
          ctx.beginPath();
          ctx.arc(px, py, p.s * 3.8, 0, TAU);
          ctx.fillStyle = `rgba(196, 220, 255, ${(finalAlpha * 0.2).toFixed(3)})`;
          ctx.fill();
        }

        ctx.beginPath();
        ctx.arc(px, py, p.s, 0, TAU);
        ctx.fillStyle = `rgba(236, 244, 255, ${finalAlpha.toFixed(3)})`;
        ctx.fill();
      }

      // 3. 3-Layer HDR Anamorphic Optical Beam (drawn BEFORE solid #030406 disc occlusion)
      const halfSpan = Math.max(radius * 1.4, Math.min(vw * 0.46, 620));

      // Layer A: Wide Volumetric Optical Mist (elliptical wash, half-height 16px)
      const mistLimbStop = Math.min(0.42, radius / halfSpan);
      ctx.save();
      ctx.translate(cx, cy);
      ctx.scale(1, 16 / halfSpan);
      const mistGrad = ctx.createRadialGradient(0, 0, 0, 0, 0, halfSpan);
      mistGrad.addColorStop(0, 'rgba(186, 212, 255, 0.24)');
      mistGrad.addColorStop(mistLimbStop, 'rgba(186, 212, 255, 0.24)');
      mistGrad.addColorStop(Math.max(mistLimbStop + 0.03, 0.45), 'rgba(170, 198, 248, 0.09)');
      mistGrad.addColorStop(1, 'rgba(170, 198, 248, 0)');
      ctx.fillStyle = mistGrad;
      ctx.beginPath();
      ctx.arc(0, 0, halfSpan, 0, TAU);
      ctx.fill();
      ctx.restore();

      // Layer B: Tapered Specular Optical Blade (two-tier silky vertical taper: 3.2px->0.6px outer, 1.6px->0.32px inner)
      const bladeHalf = halfSpan * 0.88;
      const bladeShoulderX = Math.min(radius, bladeHalf * 0.85);
      const bladeLimbOff = Math.min(0.28, radius / (2 * bladeHalf));
      const bladeFourOff = Math.min(0.45, Math.max(bladeLimbOff + 0.04, (2.4 * radius) / (2 * bladeHalf)));
      const drawBlade = (innerH, tipH, grad) => {
        ctx.beginPath();
        ctx.moveTo(cx - bladeHalf, cy - tipH);
        ctx.lineTo(cx - bladeShoulderX, cy - innerH);
        ctx.lineTo(cx + bladeShoulderX, cy - innerH);
        ctx.lineTo(cx + bladeHalf, cy - tipH);
        ctx.lineTo(cx + bladeHalf, cy + tipH);
        ctx.lineTo(cx + bladeShoulderX, cy + innerH);
        ctx.lineTo(cx - bladeShoulderX, cy + innerH);
        ctx.lineTo(cx - bladeHalf, cy + tipH);
        ctx.closePath();
        ctx.fillStyle = grad;
        ctx.fill();
      };

      const outerBladeGrad = ctx.createLinearGradient(cx - bladeHalf, cy, cx + bladeHalf, cy);
      outerBladeGrad.addColorStop(0, 'rgba(206, 226, 255, 0)');
      outerBladeGrad.addColorStop(0.5 - bladeFourOff, 'rgba(206, 226, 255, 0.16)');
      outerBladeGrad.addColorStop(0.5 - bladeLimbOff, 'rgba(224, 238, 255, 0.34)');
      outerBladeGrad.addColorStop(0.5, 'rgba(224, 238, 255, 0.38)');
      outerBladeGrad.addColorStop(0.5 + bladeLimbOff, 'rgba(224, 238, 255, 0.34)');
      outerBladeGrad.addColorStop(0.5 + bladeFourOff, 'rgba(206, 226, 255, 0.16)');
      outerBladeGrad.addColorStop(1, 'rgba(206, 226, 255, 0)');
      drawBlade(3.2, 0.6, outerBladeGrad);

      const innerBladeGrad = ctx.createLinearGradient(cx - bladeHalf, cy, cx + bladeHalf, cy);
      innerBladeGrad.addColorStop(0, 'rgba(206, 226, 255, 0)');
      innerBladeGrad.addColorStop(0.5 - bladeFourOff, 'rgba(206, 226, 255, 0.28)');
      innerBladeGrad.addColorStop(0.5 - bladeLimbOff, 'rgba(224, 238, 255, 0.62)');
      innerBladeGrad.addColorStop(0.5, 'rgba(224, 238, 255, 0.68)');
      innerBladeGrad.addColorStop(0.5 + bladeLimbOff, 'rgba(224, 238, 255, 0.62)');
      innerBladeGrad.addColorStop(0.5 + bladeFourOff, 'rgba(206, 226, 255, 0.28)');
      innerBladeGrad.addColorStop(1, 'rgba(206, 226, 255, 0)');
      drawBlade(1.6, 0.32, innerBladeGrad);

      // Layer C: Incandescent Platinum Core Filament (1.6px)
      const coreHalf = halfSpan * 0.96;
      const coreLimbOff = Math.min(0.32, (radius / coreHalf) * 0.5);
      const coreFourOff = Math.min(0.42, Math.max(coreLimbOff + 0.02, ((radius * 2.4) / coreHalf) * 0.5));
      const coreOuterOff = Math.min(0.47, Math.max(coreFourOff + 0.02, 0.35));
      const coreGrad = ctx.createLinearGradient(cx - coreHalf, cy, cx + coreHalf, cy);
      coreGrad.addColorStop(0, 'rgba(214, 228, 255, 0)');
      coreGrad.addColorStop(0.5 - coreOuterOff, 'rgba(214, 228, 255, 0.18)');
      coreGrad.addColorStop(0.5 - coreFourOff, 'rgba(238, 246, 255, 0.56)');
      coreGrad.addColorStop(0.5 - coreLimbOff, 'rgba(252, 254, 255, 0.96)');
      coreGrad.addColorStop(0.5, 'rgba(252, 254, 255, 0.96)');
      coreGrad.addColorStop(0.5 + coreLimbOff, 'rgba(252, 254, 255, 0.96)');
      coreGrad.addColorStop(0.5 + coreFourOff, 'rgba(238, 246, 255, 0.56)');
      coreGrad.addColorStop(0.5 + coreOuterOff, 'rgba(214, 228, 255, 0.18)');
      coreGrad.addColorStop(1, 'rgba(214, 228, 255, 0)');
      ctx.fillStyle = coreGrad;
      ctx.fillRect(cx - coreHalf, cy - 0.8, coreHalf * 2, 1.6);

      // 4. Directional silver-moonlight corona bloom
      const lx = cx + cA * radius * 0.96;
      const ly = cy + sA * radius * 0.96;

      const outerCorona = ctx.createRadialGradient(
        cx + cA * radius * 0.3,
        cy + sA * radius * 0.3,
        radius * 0.78,
        cx + cA * radius * 0.22,
        cy + sA * radius * 0.22,
        radius * 1.92
      );
      outerCorona.addColorStop(0, 'rgba(216,228,250,0.15)');
      outerCorona.addColorStop(0.36, 'rgba(196,214,242,0.065)');
      outerCorona.addColorStop(0.72, 'rgba(164,186,222,0.016)');
      outerCorona.addColorStop(1, 'rgba(4,5,7,0)');
      ctx.fillStyle = outerCorona;
      ctx.beginPath();
      ctx.arc(cx + cA * radius * 0.22, cy + sA * radius * 0.22, radius * 1.92, 0, TAU);
      ctx.fill();

      const peakCorona = ctx.createRadialGradient(lx, ly, 0, lx, ly, radius * 0.92);
      peakCorona.addColorStop(0, 'rgba(244,248,255,0.28)');
      peakCorona.addColorStop(0.28, 'rgba(216,228,250,0.10)');
      peakCorona.addColorStop(0.65, 'rgba(182,202,235,0.022)');
      peakCorona.addColorStop(1, 'rgba(4,5,7,0)');
      ctx.fillStyle = peakCorona;
      ctx.beginPath();
      ctx.arc(lx, ly, radius * 0.92, 0, TAU);
      ctx.fill();

      // 5. Solid #030406 obsidian total eclipse disc (occludes center of anamorphic beam)
      ctx.fillStyle = '#030406';
      ctx.beginPath();
      ctx.arc(cx, cy, radius, 0, TAU);
      ctx.fill();

      const discDepth = ctx.createRadialGradient(cx - cA * radius * 0.25, cy - sA * radius * 0.25, radius * 0.1, cx, cy, radius);
      discDepth.addColorStop(0, 'rgba(3,4,6,0)');
      discDepth.addColorStop(0.84, 'rgba(3,4,6,0)');
      discDepth.addColorStop(1, 'rgba(220,232,252,0.035)');
      ctx.fillStyle = discDepth;
      ctx.beginPath();
      ctx.arc(cx, cy, radius, 0, TAU);
      ctx.fill();

      // 6. Anti-probe grazing silver crescent specular rim (1.25px peak at lightAngle)
      const x0 = cx - cA * radius;
      const y0 = cy - sA * radius;
      const x1 = cx + cA * radius;
      const y1 = cy + sA * radius;

      const haloRim = ctx.createLinearGradient(x0, y0, x1, y1);
      haloRim.addColorStop(0, 'rgba(218,230,252,0)');
      haloRim.addColorStop(0.55, 'rgba(218,230,252,0.01)');
      haloRim.addColorStop(0.82, 'rgba(228,238,255,0.12)');
      haloRim.addColorStop(1, 'rgba(245,250,255,0.34)');
      ctx.strokeStyle = haloRim;
      ctx.lineWidth = 3.2;
      ctx.beginPath();
      ctx.arc(cx, cy, radius + 0.4, 0, TAU);
      ctx.stroke();

      const specularRim = ctx.createLinearGradient(x0, y0, x1, y1);
      specularRim.addColorStop(0, 'rgba(220,232,252,0.025)');
      specularRim.addColorStop(0.48, 'rgba(220,232,252,0.055)');
      specularRim.addColorStop(0.75, 'rgba(226,236,255,0.24)');
      specularRim.addColorStop(0.91, 'rgba(240,246,255,0.68)');
      specularRim.addColorStop(1, 'rgba(255,255,255,0.96)');
      ctx.strokeStyle = specularRim;
      ctx.lineWidth = 1.25;
      ctx.beginPath();
      ctx.arc(cx, cy, radius + 0.15, 0, TAU);
      ctx.stroke();

      // 7. Limb Grazing Diamond Hotspots right at (cx - R, cy) and (cx + R, cy)
      const hotspotR = radius * 0.26;
      const limbContacts = [
        { x: cx - radius, alpha: 0.55 + 0.3 * leftBoost },
        { x: cx + radius, alpha: 0.55 + 0.3 * rightBoost }
      ];
      for (let m = 0; m < limbContacts.length; m += 1) {
        const limb = limbContacts[m];
        const glint = ctx.createRadialGradient(limb.x, cy, 0, limb.x, cy, hotspotR);
        glint.addColorStop(0, `rgba(245, 250, 255, ${limb.alpha.toFixed(3)})`);
        glint.addColorStop(0.32, `rgba(224, 238, 255, ${(limb.alpha * 0.42).toFixed(3)})`);
        glint.addColorStop(0.68, `rgba(196, 218, 252, ${(limb.alpha * 0.1).toFixed(3)})`);
        glint.addColorStop(1, 'rgba(196, 218, 252, 0)');
        ctx.fillStyle = glint;
        ctx.beginPath();
        ctx.arc(limb.x, cy, hotspotR, 0, TAU);
        ctx.fill();
      }

      // 8. Click phase-cancellation rings
      for (let j = pulses.length - 1; j >= 0; j -= 1) {
        const pl = pulses[j];
        const t = (now - pl.start) / PULSE_DURATION_MS;
        if (t >= 1) {
          pulses.splice(j, 1);
          continue;
        }
        const ease = 1 - Math.pow(1 - t, 3);
        const pr = 4 + PULSE_MAX_EXPANSION * ease;
        const al = 0.42 * Math.pow(1 - t, 1.7);
        ctx.strokeStyle = `rgba(224,234,250,${al.toFixed(3)})`;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.arc(pl.x, pl.y, pr, 0, TAU);
        ctx.stroke();
      }
    };

    let rafId = 0;
    let lastTime = performance.now();

    const tick = (now) => {
      rafId = 0;
      if (document.hidden || reducedMotion) return;
      const dtSec = Math.min(0.05, Math.max(0, (now - lastTime) / 1000));
      lastTime = now;
      drawScene(now, dtSec);
      rafId = window.requestAnimationFrame(tick);
    };

    const startLoop = () => {
      if (reducedMotion) {
        drawScene(performance.now(), 0);
        return;
      }
      if (!rafId && !document.hidden) {
        lastTime = performance.now();
        rafId = window.requestAnimationFrame(tick);
      }
    };

    const stopLoop = () => {
      if (rafId) {
        window.cancelAnimationFrame(rafId);
        rafId = 0;
      }
    };

    const handleResize = () => {
      updateLayout();
      if (reducedMotion) {
        drawScene(performance.now(), 0);
      }
    };

    const handlePointerMove = (e) => {
      pointerX = e.clientX;
      pointerY = e.clientY;
      pointerActive = true;
      lastPointerMove = performance.now();
    };

    const handlePointerDown = (e) => {
      const now = performance.now();
      pointerX = e.clientX;
      pointerY = e.clientY;
      pointerActive = true;
      lastPointerMove = now;
      if (!reducedMotion) {
        if (pulses.length >= 8) pulses.shift();
        pulses.push({ x: e.clientX, y: e.clientY, start: now });
        const maxR = Math.max(radius * 5.2, Math.hypot(vw, vh) * 0.54);
        const radialSpan = maxR - radius * 1.14;
        for (let k = 0; k < particles.length; k += 1) {
          const p = particles[k];
          const baseR = radius * 1.14 + Math.pow(p.u, 1.18) * radialSpan;
          const px = cx + Math.cos(p.a) * baseR + p.ox;
          const py = cy + Math.sin(p.a) * baseR + p.oy;
          const dx = px - e.clientX;
          const dy = py - e.clientY;
          const d2 = dx * dx + dy * dy;
          if (d2 < REPULSION_RADIUS_SQ && d2 > 0.01) {
            const dist = Math.sqrt(d2);
            const imp = (1 - dist / REPULSION_RADIUS) * 180;
            p.vx += (dx / dist) * imp;
            p.vy += (dy / dist) * imp;
          }
        }
      }
    };

    const handlePointerLeave = () => {
      pointerActive = false;
    };

    const handleVisibilityChange = () => {
      if (document.hidden) {
        stopLoop();
      } else {
        startLoop();
      }
    };

    const handleMotionChange = (e) => {
      reducedMotion = e.matches;
      stopLoop();
      startLoop();
    };

    updateLayout();
    startLoop();

    window.addEventListener('resize', handleResize);
    window.addEventListener('pointermove', handlePointerMove, { passive: true });
    window.addEventListener('pointerdown', handlePointerDown, { passive: true });
    document.addEventListener('pointerleave', handlePointerLeave, { passive: true });
    window.addEventListener('blur', handlePointerLeave);
    document.addEventListener('visibilitychange', handleVisibilityChange);
    if (reducedMotionQuery?.addEventListener) {
      reducedMotionQuery.addEventListener('change', handleMotionChange);
    }

    return () => {
      stopLoop();
      window.removeEventListener('resize', handleResize);
      window.removeEventListener('pointermove', handlePointerMove);
      window.removeEventListener('pointerdown', handlePointerDown);
      document.removeEventListener('pointerleave', handlePointerLeave);
      window.removeEventListener('blur', handlePointerLeave);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      if (reducedMotionQuery?.removeEventListener) {
        reducedMotionQuery.removeEventListener('change', handleMotionChange);
      }
    };
  }, []);

  return (
    <div style={VIEWPORT_STYLE}>
      <canvas ref={canvasRef} aria-hidden="true" style={CANVAS_STYLE} />

      <main style={STAGE_STYLE} aria-label="404">
        <div style={MONOLITH_ROW_STYLE} aria-hidden="true">
          <svg ref={leftFourRef} viewBox="0 0 100 140" style={NUMERAL_SVG_STYLE}>
            <defs>
              <linearGradient id="stealth-four-left-fill" x1="100%" y1="0%" x2="0%" y2="0%">
                <stop offset="0%" stopColor="#E8F1FF" stopOpacity="0.068" />
                <stop offset="34%" stopColor="#C8DAF6" stopOpacity="0.018" />
                <stop offset="56%" stopColor="#A4B8DC" stopOpacity="0" />
                <stop offset="100%" stopColor="#A4B8DC" stopOpacity="0" />
              </linearGradient>
              <linearGradient id="stealth-four-left-stroke" x1="100%" y1="0%" x2="0%" y2="0%">
                <stop offset="0%" stopColor="#F4F8FF" stopOpacity="0.62" />
                <stop offset="28%" stopColor="#DCE8FC" stopOpacity="0.30" />
                <stop offset="54%" stopColor="#BACAE6" stopOpacity="0.055" />
                <stop offset="72%" stopColor="#BACAE6" stopOpacity="0" />
                <stop offset="100%" stopColor="#BACAE6" stopOpacity="0" />
              </linearGradient>
            </defs>
            <path
              d={FOUR_PATH}
              fillRule="evenodd"
              fill="url(#stealth-four-left-fill)"
              stroke="url(#stealth-four-left-stroke)"
              strokeWidth="1.15"
              vectorEffect="non-scaling-stroke"
            />
          </svg>

          <div ref={spacerRef} style={ECLIPSE_SPACER_STYLE} />

          <svg ref={rightFourRef} viewBox="0 0 100 140" style={NUMERAL_SVG_STYLE}>
            <defs>
              <linearGradient id="stealth-four-right-fill" x1="0%" y1="0%" x2="100%" y2="0%">
                <stop offset="0%" stopColor="#E8F1FF" stopOpacity="0.068" />
                <stop offset="34%" stopColor="#C8DAF6" stopOpacity="0.018" />
                <stop offset="56%" stopColor="#A4B8DC" stopOpacity="0" />
                <stop offset="100%" stopColor="#A4B8DC" stopOpacity="0" />
              </linearGradient>
              <linearGradient id="stealth-four-right-stroke" x1="0%" y1="0%" x2="100%" y2="0%">
                <stop offset="0%" stopColor="#F4F8FF" stopOpacity="0.62" />
                <stop offset="28%" stopColor="#DCE8FC" stopOpacity="0.30" />
                <stop offset="54%" stopColor="#BACAE6" stopOpacity="0.055" />
                <stop offset="72%" stopColor="#BACAE6" stopOpacity="0" />
                <stop offset="100%" stopColor="#BACAE6" stopOpacity="0" />
              </linearGradient>
            </defs>
            <path
              d={FOUR_PATH}
              fillRule="evenodd"
              fill="url(#stealth-four-right-fill)"
              stroke="url(#stealth-four-right-stroke)"
              strokeWidth="1.15"
              vectorEffect="non-scaling-stroke"
            />
          </svg>
        </div>

        <div style={CAPTION_WRAP_STYLE}>
          <span style={CAPTION_HAIRLINE_STYLE} aria-hidden="true" />
          <span style={CAPTION_TEXT_STYLE}>NOT FOUND</span>
        </div>
      </main>

      <div style={PERIMETER_STYLE} aria-hidden="true">
        {CROSSHAIR_POSITIONS.map(({ key, ...pos }) => (
          <span
            key={key}
            style={{
              position: 'absolute',
              width: '8px',
              height: '8px',
              ...pos
            }}
          >
            <span
              style={{
                position: 'absolute',
                top: '3.5px',
                left: 0,
                width: '8px',
                height: '1px',
                background: 'rgba(255,255,255,0.18)'
              }}
            />
            <span
              style={{
                position: 'absolute',
                top: 0,
                left: '3.5px',
                width: '1px',
                height: '8px',
                background: 'rgba(255,255,255,0.18)'
              }}
            />
          </span>
        ))}

        <span style={TELEMETRY_TL_STYLE}>404 // NULL</span>

        <span style={TELEMETRY_TR_STYLE}>
          <span style={HOLLOW_DOT_STYLE} />
          <span>0x0194</span>
        </span>

        <span style={SCALE_TICKS_WRAP_STYLE}>
          <span style={{ width: '1px', height: '9px', background: 'rgba(255,255,255,0.14)' }} />
          <span style={{ width: '1px', height: '5px', background: 'rgba(255,255,255,0.14)' }} />
          <span style={{ width: '1px', height: '5px', background: 'rgba(255,255,255,0.14)' }} />
        </span>

        <span ref={readoutRef} style={TELEMETRY_BR_STYLE}>
          —
        </span>
      </div>

      <svg aria-hidden="true" style={GRAIN_SVG_STYLE}>
        <filter id="stealth-obsidian-grain">
          <feTurbulence type="fractalNoise" baseFrequency="0.82" numOctaves="3" stitchTiles="stitch" />
        </filter>
        <rect width="100%" height="100%" filter="url(#stealth-obsidian-grain)" />
      </svg>
    </div>
  );
}
