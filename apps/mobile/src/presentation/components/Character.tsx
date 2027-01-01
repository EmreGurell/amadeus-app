import { GLView, type ExpoWebGLRenderingContext } from 'expo-gl';
import { memo, useEffect, useMemo, useRef, useState } from 'react';
import { PixelRatio, StyleSheet, View } from 'react-native';
import Svg, { Circle, Ellipse } from 'react-native-svg';
import type { BotCharacter } from '../character/bot-character.ts';
import { characterModel, idlePose, MAX_SOLIDS, packSolids } from '../character/bot-character-model.ts';
import { characterColors, EYES, FRAGMENT, MOUTHS, UNIFORMS, VERTEX } from '../character/bot-character-shader.ts';

// Drawn this much larger than shown, for smooth edges. The simulator draws GL on the processor, so a build for it
// (EXPO_PUBLIC_SIM=1) draws few pixels.
const SIM = process.env.EXPO_PUBLIC_SIM === '1';
const OVER = SIM ? 0.3 : 1.25;
// The first picture makes the GL side stop for a moment, so it waits for the opening animation or the page's own entrance;
// until then the flat face stands there.
const OPENED = Date.now();
const firstWait = () => Math.max(350, OPENED + 1500 - Date.now());
const FRAME_MS = SIM ? 1500 : 1000 / 30;

/** The desktop's live 3D character (bot-character-gl.ts), same shader, on the phone's GL surface. */
export const Character = memo(function Character({ character, size, moving = true, onFrames }: {
  character: BotCharacter; size: number; moving?: boolean; onFrames?: (perSecond: number) => void;
}) {
  const made = useMemo(() => { const model = characterModel(character); return { character, model, packed: packSolids(model) }; }, [character]);
  const now = useRef({ made, moving, onFrames });
  now.current = { made, moving, onFrames };
  const [shown, setShown] = useState(false);
  const [ready, setReady] = useState(false);
  useEffect(() => { const wait = setTimeout(() => setReady(true), firstWait()); return () => clearTimeout(wait); }, []);
  const frame = useRef(0);
  const gone = useRef(false);
  useEffect(() => { gone.current = false; return () => { gone.current = true; cancelAnimationFrame(frame.current); }; }, []);

  const start = (gl: ExpoWebGLRenderingContext) => {
    const program = gl.createProgram()!;
    for (const [kind, source] of [[gl.VERTEX_SHADER, VERTEX], [gl.FRAGMENT_SHADER, FRAGMENT]] as const) {
      const shader = gl.createShader(kind)!;
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) console.warn('character shader:', gl.getShaderInfoLog(shader));
      gl.attachShader(program, shader);
    }
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) { console.warn('character program:', gl.getProgramInfoLog(program)); return; }
    gl.useProgram(program);
    gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
    const corner = gl.getAttribLocation(program, 'a');
    gl.enableVertexAttribArray(corner);
    gl.vertexAttribPointer(corner, 2, gl.FLOAT, false, 0, 0);
    const at = Object.fromEntries(UNIFORMS.map((name) => [name, gl.getUniformLocation(program, name)])) as Record<(typeof UNIFORMS)[number], WebGLUniformLocation | null>;
    gl.viewport(0, 0, gl.drawingBufferWidth, gl.drawingBufferHeight);
    gl.clearColor(0, 0, 0, 0);

    const began = performance.now();
    let first = true, last = -Infinity, drawn: unknown = null, count = 0, since = began;
    const tick = (time: number) => {
      if (gone.current) return;
      frame.current = requestAnimationFrame(tick);
      const { made: m, moving: on, onFrames: tell } = now.current;
      if (time - last < FRAME_MS - 2 || (!on && drawn === m)) return;
      last = time; drawn = m;
      const { character: c, model, packed } = m;
      const pose = idlePose(on ? performance.now() - began : 0);
      const visor = c.extras.includes('visor');
      gl.clear(gl.COLOR_BUFFER_BIT);
      gl.uniform1i(at.uCount, Math.min(MAX_SOLIDS, model.solids.length));
      gl.uniform1i(at.uBase, model.base);
      gl.uniform4fv(at.uP, packed);
      gl.uniform3fv(at.uCol, new Float32Array(characterColors(c.colors, visor)));
      gl.uniform4f(at.uEye, c.eyes.gap, c.eyes.y, c.eyes.width, c.eyes.height);
      gl.uniform4f(at.uEye2, EYES[c.eyes.style], c.eyes.tilt * Math.PI / 180, pose.open, visor ? 1 : 0);
      gl.uniform4f(at.uMouth, MOUTHS[c.mouth.style], model.mouthY, c.mouth.size, 0);
      gl.uniform4f(at.uCheek, c.extras.includes('cheeks') ? 1 : 0, c.eyes.gap + 0.22, c.eyes.y - 0.24, 0.17);
      gl.uniform4f(at.uBelly, c.extras.includes('belly') ? 1 : 0, -0.78 * c.body.height, 0.62 * c.body.width, 0.52 * c.body.height);
      gl.uniform2f(at.uLook, pose.lookX, pose.lookY);
      gl.uniform3f(at.uView, model.scale, model.offsetX, model.offsetY);
      gl.uniform2f(at.uTurn, c.view.turn * Math.PI / 180 + pose.turn, c.view.tilt * Math.PI / 180 + pose.tilt);
      gl.uniform2f(at.uMove, pose.lift, pose.stretch);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
      gl.endFrameEXP();
      if (first) {
        first = false;
        // Drawing is queued on another thread; reading a pixel back waits for it, so the flat face stays until this one is there.
        gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, new Uint8Array(4));
        // The surface itself comes on the screen a frame or two later.
        setTimeout(() => { if (!gone.current) setShown(true); }, 120);
      }
      count++;
      if (time - since > 2000) { tell?.(Math.round(count * 1000 / (time - since))); count = 0; since = time; }
    };
    frame.current = requestAnimationFrame(tick);
  };

  const side = PixelRatio.roundToNearestPixel(size * OVER);
  return <View accessible accessibilityRole="image" accessibilityLabel={character.name} style={{ width: size, height: size, alignItems: 'center', justifyContent: 'center' }}>
    {!shown && <Svg viewBox="-1.5 -1.5 3 3" style={StyleSheet.absoluteFill}>
      <Circle r="1" fill={character.colors.body} />
      {[-1, 1].map((side) => <Ellipse key={side} cx={side * character.eyes.gap} cy={-character.eyes.y} rx={character.eyes.width} ry={character.eyes.height} fill={character.colors.eyes} />)}
    </Svg>}
    {ready && <GLView msaaSamples={0} onContextCreate={start} style={{ width: side, height: side, transform: [{ scale: 1 / OVER }], backgroundColor: 'transparent' }} />}
  </View>;
});
