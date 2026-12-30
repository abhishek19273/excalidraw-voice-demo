/** The orb: a small WebGL sphere that moves with whoever is speaking.
 *
 * Levels arrive many times a second, so they come in through a ref and are
 * eased here, frame by frame, without rendering React. Where WebGL is missing
 * the canvas stays empty and the CSS gradient behind it is the orb.
 */
import { useEffect, useRef } from "react";
import type { RefObject } from "react";

export type Who = "off" | "busy" | "idle" | "user" | "bot";

type Look = { a: number[]; b: number[]; c: number[]; speed: number };

const LOOKS: Record<Who, Look> = {
  off: { a: [0.41, 0.4, 0.86], b: [0.68, 0.64, 0.98], c: [0.93, 0.9, 1.0], speed: 0.25 },
  busy: { a: [0.41, 0.4, 0.86], b: [0.96, 0.62, 0.42], c: [1.0, 0.93, 0.86], speed: 1.5 },
  idle: { a: [0.36, 0.35, 0.86], b: [0.45, 0.68, 0.98], c: [0.9, 0.95, 1.0], speed: 0.45 },
  user: { a: [0.03, 0.5, 0.4], b: [0.25, 0.82, 0.6], c: [0.88, 1.0, 0.92], speed: 0.9 },
  bot: { a: [0.36, 0.25, 0.88], b: [0.93, 0.42, 0.72], c: [1.0, 0.9, 0.95], speed: 0.9 },
};

const VERTEX = `attribute vec2 p; varying vec2 uv; void main() { uv = p; gl_Position = vec4(p, 0.0, 1.0); }`;

const FRAGMENT = `
precision highp float;
varying vec2 uv;
uniform float t, level;
uniform vec3 a, b, c;

float hash(vec2 p) { p = fract(p * vec2(123.34, 456.21)); p += dot(p, p + 45.32); return fract(p.x * p.y); }
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p);
  f = f * f * (3.0 - 2.0 * f);
  return mix(mix(hash(i), hash(i + vec2(1, 0)), f.x),
             mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), f.x), f.y);
}
float fbm(vec2 p) {
  float v = 0.0, k = 0.5;
  for (int i = 0; i < 4; i++) { v += k * noise(p); p = p * 2.03 + 17.0; k *= 0.5; }
  return v;
}

void main() {
  vec2 p = uv * 1.3;
  float r = length(p);
  vec2 dir = p / max(r, 0.001);

  // The edge breathes when quiet and ripples with the voice.
  float edge = 0.84 + 0.012 * sin(t * 1.6)
             + level * (0.08 + 0.26 * (noise(dir * 1.7 + t * 1.3) - 0.5));
  float d = r / edge;

  // Seen as a sphere: what is inside stretches towards the rim.
  float z = sqrt(max(0.0, 1.0 - d * d));
  vec2 q = p / (0.55 + z) * (1.15 - 0.25 * level);
  vec2 warp = vec2(fbm(q * 1.6 + t * 0.32), fbm(q * 1.6 - t * 0.27 + 8.0));
  float flow = fbm(q * 1.4 + warp * (1.8 + level) + t * 0.18);

  vec3 col = mix(a, b, smoothstep(0.25, 0.72, flow));
  col = mix(col, c, smoothstep(0.5, 0.95, warp.x * 0.75 + flow * 0.5) * (0.65 + 0.35 * level));
  col += c * 0.32 * pow(max(0.0, 1.0 - length(p - vec2(-0.27, 0.36)) * 1.7), 2.0);
  col = mix(col, a * 0.75, 0.45 * pow(1.0 - z, 3.0));

  float inside = 1.0 - smoothstep(0.975, 1.0, d);
  float halo = (0.16 + 0.5 * level) * pow(max(0.0, 1.0 - max(0.0, r - edge) / (1.3 - edge)), 3.0);
  float alpha = mix(halo, 1.0, inside);
  gl_FragColor = vec4(mix(b, col, inside) * alpha, alpha);
}`;

function program(gl: WebGLRenderingContext): WebGLProgram | null {
  const made = gl.createProgram();
  for (const [type, source] of [
    [gl.VERTEX_SHADER, VERTEX],
    [gl.FRAGMENT_SHADER, FRAGMENT],
  ] as const) {
    const shader = gl.createShader(type);
    if (!shader) return null;
    gl.shaderSource(shader, source);
    gl.compileShader(shader);
    gl.attachShader(made, shader);
  }
  gl.linkProgram(made);
  return gl.getProgramParameter(made, gl.LINK_STATUS) ? made : null;
}

export function Orb({ who, level }: { who: Who; level: RefObject<number> }) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const whoNow = useRef(who);
  useEffect(() => {
    whoNow.current = who;
  }, [who]);

  useEffect(() => {
    const el = canvas.current;
    const gl = el?.getContext("webgl", { alpha: true, premultipliedAlpha: true });
    const prog = gl && program(gl);
    if (!el || !gl || !prog) return;

    // Twice the largest size it is shown at, so it stays sharp as it grows.
    el.width = el.height = 320;
    gl.viewport(0, 0, 320, 320);
    gl.useProgram(prog);
    gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
    const at = gl.getAttribLocation(prog, "p");
    gl.enableVertexAttribArray(at);
    gl.vertexAttribPointer(at, 2, gl.FLOAT, false, 0, 0);
    const u = Object.fromEntries(
      ["t", "level", "a", "b", "c"].map((n) => [n, gl.getUniformLocation(prog, n)]),
    );

    const still = matchMedia("(prefers-reduced-motion: reduce)");
    const look = structuredClone(LOOKS[whoNow.current]);
    let time = 0;
    let loud = 0;
    let last = performance.now();
    let frame = requestAnimationFrame(function draw(now) {
      const dt = Math.min(0.05, (now - last) / 1000);
      last = now;
      const goal = LOOKS[whoNow.current];
      const ease = 1 - Math.exp(-dt * 6);
      for (const k of ["a", "b", "c"] as const) {
        for (let i = 0; i < 3; i++) look[k][i] += (goal[k][i] - look[k][i]) * ease;
      }
      look.speed += (goal.speed - look.speed) * ease;
      // Quick to rise with a syllable, slower to settle after it.
      const target = still.matches ? 0 : Math.min(1, (level.current ?? 0) * 2.2);
      loud += (target - loud) * (1 - Math.exp(-dt * (target > loud ? 22 : 7)));
      time += still.matches ? 0 : dt * (look.speed + loud * 1.4);

      gl.uniform1f(u.t, time);
      gl.uniform1f(u.level, loud);
      gl.uniform3fv(u.a, look.a);
      gl.uniform3fv(u.b, look.b);
      gl.uniform3fv(u.c, look.c);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
      el.dataset.ready = "true";
      frame = requestAnimationFrame(draw);
    });
    return () => cancelAnimationFrame(frame);
  }, [level]);

  return <canvas ref={canvas} aria-hidden />;
}
