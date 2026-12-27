import { clamp, hash, layeredNoise, mix, noise, shadeChar, smooth, TAU, type AsciiGrid, type SceneFactory } from "./grid";

interface DiscHit { radius: number; angle: number; side: number }
interface DiscCell { column: number; row: number; hits: DiscHit[] }

const VIEW_TILT = 1.43, VIEW_ROLL = .16, CAMERA_DISTANCE = 26, DISC_INNER = 2.4, DISC_OUTER = 10;

// Follows one ray of light past the hole (radius 1) and collects where it crosses the glowing disc (the plane y = 0).
function traceRay(a: number, b: number): { hits: DiscHit[]; swallowed: boolean } {
  const cos = Math.cos(VIEW_TILT), sin = Math.sin(VIEW_TILT);
  const right = a * Math.cos(VIEW_ROLL) - b * Math.sin(VIEW_ROLL), up = a * Math.sin(VIEW_ROLL) + b * Math.cos(VIEW_ROLL);
  let x = right, y = up * sin + CAMERA_DISTANCE * cos, z = -up * cos + CAMERA_DISTANCE * sin;
  let vx = 0, vy = -cos, vz = -sin;
  const spin = (y * vz - z * vy) ** 2 + (z * vx - x * vz) ** 2 + (x * vy - y * vx) ** 2;
  const hits: DiscHit[] = [];
  for (let step = 0; step < 260; step++) {
    const r = Math.sqrt(x * x + y * y + z * z);
    if (r < 1) return { hits, swallowed: true };
    if (r > 30 && step > 20) break;
    const dt = Math.max(.05, r * .07), pull = -1.5 * spin / r ** 5 * dt;
    vx += x * pull; vy += y * pull; vz += z * pull;
    const nx = x + vx * dt, ny = y + vy * dt, nz = z + vz * dt;
    if (y * ny < 0) {
      const t = y / (y - ny), hx = mix(x, nx, t), hz = mix(z, nz, t), radius = Math.hypot(hx, hz);
      if (radius > DISC_INNER && radius < DISC_OUTER && hits.length < 2) hits.push({ radius, angle: Math.atan2(hz, hx), side: hx / radius });
    }
    x = nx; y = ny; z = nz;
  }
  return { hits, swallowed: false };
}

// The bent paths never change, so they are traced once per size; a frame only turns the disc's texture.
function traceView(grid: AsciiGrid): { disc: DiscCell[]; stars: [number, number][] } {
  const scale = Math.min(grid.height * .5, grid.width * .36) / 9.5;
  const cells: DiscCell[] = [], stars: [number, number][] = [], lit = new Uint8Array(grid.columns * grid.rows);
  for (let row = 0; row < grid.rows; row++) for (let column = 0; column < grid.columns; column++) {
    const { hits, swallowed } = traceRay((grid.centerX(column) - grid.width / 2) / scale, (grid.height * .45 - grid.centerY(row)) / scale);
    if (hits.length > 0) {
      cells.push({ column, row, hits });
      lit[row * grid.columns + column] = 1;
    } else if (!swallowed && hash(column, row) > .988) stars.push([column, row]);
  }
  // Rays that graze the hole hit the disc in single stray cells; drop those with few lit neighbours.
  const disc = cells.filter(({ column, row }) => {
    let neighbours = 0;
    for (let y = Math.max(0, row - 1); y <= Math.min(grid.rows - 1, row + 1); y++)
      for (let x = Math.max(0, column - 1); x <= Math.min(grid.columns - 1, column + 1); x++) neighbours += lit[y * grid.columns + x];
    return neighbours > 5;
  });
  return { disc, stars };
}

export const blackHole: SceneFactory = (grid) => {
  const { disc, stars } = traceView(grid);
  const knots = 24;
  const streak = (ring: number, angle: number) => {
    const turned = angle / TAU + grid.time * .08 / (ring / 13) ** 1.5;
    const at = (turned - Math.floor(turned)) * knots, i = Math.floor(at);
    return mix(hash(i % knots, ring + 70), hash((i + 1) % knots, ring + 70), smooth(0, 1, at - i));
  };
  return () => {
    for (const [column, row] of stars) {
      const light = .2 + .3 * hash(row, column) * (.5 + .5 * Math.sin(grid.time + column));
      grid.put(column, row, light > .36 ? "+" : ".", light);
    }
    for (const { column, row, hits } of disc) {
      let light = 0;
      for (const { radius, angle, side } of hits) {
        const at = radius * 2.6, ring = Math.floor(at);
        const texture = mix(streak(ring, angle), streak(ring + 1, angle), at - ring);
        light += (.42 + .5 * texture) * smooth(DISC_INNER, 2.7, radius) * (1 - smooth(3.6, 9.6, radius)) * (1.02 - .34 * side) * 1.12;
      }
      light = clamp(light);
      if (light > .05) grid.put(column, row, shadeChar(light), light, true);
    }
  };
};

export const ringedPlanet: SceneFactory = (grid) => {
  const radius = Math.min(grid.height * .27, grid.width * .21), cx = grid.width / 2, cy = grid.height * .45;
  const cos = Math.cos(-.3), sin = Math.sin(-.3), flattening = .25;
  const globeLight = (a: number, b: number, u: number, v: number, ringRadius: number) => {
    const z = Math.sqrt(1 - u * u - v * v), lit = clamp(-a * .62 - b * .38 + z * .62 + .06);
    const longitude = Math.asin(clamp(u / Math.sqrt(1 - v * v + .0001), -1, 1));
    const cloud = layeredNoise(longitude * 2.2 + grid.time * .13, v * 7), band = .5 + .5 * Math.sin(v * 17 + cloud * 5);
    const ringShadow = v < 0 && v > -.4 && Math.abs(ringRadius - 1.7) < .35 ? .55 : 1;
    return Math.max(lit * (.3 + .55 * band + .3 * cloud) * ringShadow, .06);
  };
  const ringLight = (u: number, v: number, ringRadius: number) => {
    const gap = Math.abs(ringRadius - 1.86) < .045 ? .1 : 1, globeShadow = v < 0 && u > .1 && u < 1.25 ? .25 : 1;
    const dust = noise(Math.atan2(v / flattening, u) * 7 + grid.time * .5, ringRadius * 16);
    return (.22 + .42 * noise(ringRadius * 24, 3) + .2 * dust) * gap * globeShadow
      * smooth(1.3, 1.38, ringRadius) * (1 - smooth(2.12, 2.25, ringRadius));
  };
  return () => {
    grid.stars(95);
    grid.shade((x, y, column, row) => {
      const a = (x - cx) / radius, b = (y - cy) / radius, u = a * cos + b * sin, v = -a * sin + b * cos;
      const onGlobe = u * u + v * v < 1, ringRadius = Math.hypot(u, v / flattening);
      let light = onGlobe ? globeLight(a, b, u, v, ringRadius) : 0;
      // The far half of the ring passes behind the globe, the near half in front of it.
      if (ringRadius > 1.3 && ringRadius < 2.25 && !(onGlobe && v < 0)) light = ringLight(u, v, ringRadius);
      if (light > .05) grid.wipe(column, row);
      return clamp(light);
    });
  };
};
