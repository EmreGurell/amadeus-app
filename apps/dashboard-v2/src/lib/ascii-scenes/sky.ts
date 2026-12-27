import { bump, CELL_HEIGHT, clamp, hash, mix, noise, shadeChar, smooth, strokeChar, TAU, type AsciiGrid, type SceneFactory } from "./grid";

// The face is painted in its own units: 0,0 between the eyes, 1 = about the height of the forehead and nose.
// `m` is the distance from the middle line, `side` the light falling from the left.
const FACE_HALF_WIDTH = .6;

function faceLight(u: number, v: number, m: number, edge: number, side: number): number {
  let light = .7 * side * Math.pow(1 - edge * edge, .33);
  light *= 1 - .93 * bump((m - .25) / .155, (v + .1) / .085); // eye sockets
  light += .4 * side * bump((v + .245 - .5 * (m - .22) ** 2) / .045, (m - .25) / .17); // brows
  light *= 1 - .6 * bump((v + .245) / .12, m / .045);
  light *= 1 - .75 * bump((u - .115) / .05, (v - .06) / .2); // nose: shadow, ridge, nostrils
  light += .42 * bump((u + .01) / .05, (v - .03) / .24);
  light *= 1 - .8 * bump((v - .29) / .035, m / .12);
  light += .16 * side * bump((m - .37) / .1, (v - .1) / .09); // cheekbones
  light *= 1 - .35 * bump((v + .42) / .02, m / .28); // forehead lines
  return light * (1 - .35 * bump((v + .5) / .02, m / .22));
}

const beardHalfWidth = (v: number) => .66 + .14 * smooth(.1, .6, v) - .62 * smooth(.62, 1.75, v);

function beardLight(u: number, v: number, m: number, side: number, t: number): number {
  const across = m / beardHalfWidth(v);
  const strand = .5 + .5 * Math.cos(across * 17 + Math.sin(v * 7 - t * 1.7 + across * 5) * 1.7 + (u < 0 ? .9 : 0));
  const light = (.24 + .56 * strand) * side * (1 - smooth(1.25, 1.75, v)) * (1 - .45 * across ** 5) * (.7 + .3 * smooth(.25, .6, v));
  const mouth = bump((v - .535) / .04, m / .17), moustache = bump((v - .43 - m * m * 1.1) / .055, (m - .16) / .17);
  return Math.max(light * (1 - mouth * .97), .8 * moustache * side);
}

function hairLight(u: number, v: number, m: number, side: number, t: number): number {
  const y = v + .05, radius = Math.hypot(m * 1.02, y * (y < 0 ? .86 : .62));
  const edge = 1.02 + .07 * Math.sin(Math.atan2(y, m) * 6 + t * 1.3) + .04 * Math.sin(v * 11 - t * 2);
  const inside = 1 - smooth(edge - .16, edge + .1, radius);
  if (inside <= 0) return 0;
  const parting = u < 0 ? 1 : 0;
  const crown = radius * 30 - Math.atan2(m, -y) * 3 + parting, sides = m * 30 + Math.sin(v * 8 - t * 1.5 + m * 3) * 2 + parting;
  const strand = .5 + .5 * Math.cos(mix(crown, sides, smooth(-.6, -.1, y)));
  return (.17 + .5 * strand) * side * inside * (1 - smooth(.7, 1.05, v) * .8) * (.55 + .45 * smooth(.58, .7, Math.hypot(m, v * .63)));
}

export const skyFace: SceneFactory = (grid) => {
  const { width, height } = grid;
  const size = Math.min(height * .262, width * .3), cx = width / 2, cy = height * .375;

  const drawEyes = () => {
    const glow = .7 + .3 * Math.sin(grid.time * .7);
    const middle = Math.round(cx / grid.cellWidth - .5), row = Math.round((cy - .1 * size) / CELL_HEIGHT - .5);
    for (const side of [-1, 1]) {
      const column = middle + side * Math.round(.25 * size / grid.cellWidth);
      for (let i = -3; i <= 3; i++) {
        grid.replace(column + i, row, i === 0 ? "@" : Math.abs(i) < 2 ? "=" : "-", (1 - Math.abs(i) * .24) * glow, true);
      }
      grid.replace(column, row - 1, "'", .6 * glow, true);
      grid.replace(column, row + 1, ".", .6 * glow, true);
    }
  };

  return () => {
    grid.stars(100, grid.rows, .45);
    const t = grid.time * .3, sway = .2 * Math.sin(grid.time * .16);
    for (let row = 0; row < grid.rows; row++) for (let column = 0; column < grid.columns; column++) {
      const u = (grid.centerX(column) - cx) / size, v = (grid.centerY(row) - cy) / size, m = Math.abs(u);
      if (m > 1.7 || v < -1.4 || v > 1.9) continue;
      const side = 1 - .5 * smooth(-.35, .55, u + sway);
      const edge = (m / FACE_HALF_WIDTH) ** 2 + (v / .95) ** 2;
      const beardTop = .36 - .62 * smooth(.34, .58, m) - .02 * Math.cos(m * 20);
      let light = 0;
      if (v > -.66 + m * m * .55 && v < beardTop && edge < 1) light = faceLight(u, v, m, edge, side);
      else if (v >= beardTop && v > -.2 && m < beardHalfWidth(v) + .045 * Math.sin(v * 8 - t * 2)) light = beardLight(u, v, m, side, t);
      else if (v < 1.15) light = hairLight(u, v, m, side, t);
      // The ends come apart into the sky.
      const loose = smooth(.8, 1.35, Math.hypot(m, v * .62));
      if (loose > 0 && hash(column, row + Math.floor(t * 1.5 + hash(column, row) * 4) * 7) < loose * .75) light *= .35;
      light = clamp(light);
      if (light > .05) grid.replace(column, row, shadeChar(light), light);
      else if (m < .6 && Math.abs(v) < .7) grid.wipe(column, row);
    }
    drawEyes();
  };
};

// Uranus lies on its side: the rings, which circle its equator, stand almost upright.
const URANUS_RINGS = [[1.5, .3], [1.62, .38], [1.7, .26], [1.92, .8]];
const URANUS_MOONS = [[2.35, .42, 0], [2.75, .3, 2], [3.2, .22, 4], [3.7, .16, 1]];
const RING_FLATTENING = .3;

export const uranus: SceneFactory = (grid) => {
  const radius = Math.min(grid.height * .2, grid.width * .17), cx = grid.width / 2, cy = grid.height * .44;
  return () => {
    grid.stars(90);
    const tilt = 1.36 + Math.sin(grid.time * .07) * .05, cos = Math.cos(tilt), sin = Math.sin(tilt);
    const orbit = (distance: number, angle: number) => {
      const u = Math.cos(angle) * distance, v = Math.sin(angle) * distance * RING_FLATTENING;
      return { x: cx + (u * cos - v * sin) * radius, y: cy + (u * sin + v * cos) * radius };
    };
    const ringHalf = (distance: number, light: number, front: boolean) => {
      const steps = 360, start = front ? 0 : Math.PI;
      let previous = orbit(distance, start);
      for (let i = 1; i <= steps; i++) {
        const angle = start + i / steps * Math.PI, point = orbit(distance, angle);
        const shimmer = .72 + .28 * Math.sin(angle * 2 + distance * 9 - grid.time * .4);
        const column = point.x / grid.cellWidth, row = point.y / CELL_HEIGHT;
        if (front) grid.wipe(column, row);
        grid.put(column, row, strokeChar(point.x - previous.x, point.y - previous.y), light * shimmer, true);
        previous = point;
      }
    };
    for (const [distance, light] of URANUS_RINGS) ringHalf(distance, light * .72, false);
    grid.disc(cx, cy, radius, (a, b, column, row) => {
      const z = Math.sqrt(1 - a * a - b * b), u = a * cos + b * sin, v = -a * sin + b * cos;
      const lit = clamp(-a * .6 - b * .42 + z * .62), latitude = v * .93 + z * .3;
      const band = .5 + .5 * Math.sin(latitude * 8 + .5 * Math.sin(u * 3 + grid.time * .18));
      const cloud = noise(u * 2.4 + grid.time * .16, latitude * 9) ** 4;
      const light = clamp(lit * (.68 + .24 * band) + cloud * .4 * lit + .1 * (1 - z) ** 3 + .035);
      grid.replace(column, row, shadeChar(light), light, true);
    });
    for (const [distance, light] of URANUS_RINGS) ringHalf(distance, light, true);
    URANUS_MOONS.forEach(([distance, speed, offset], i) => {
      const angle = grid.time * speed + offset, { x, y } = orbit(distance, angle);
      if (Math.sin(angle) < 0 && Math.hypot(x - cx, y - cy) < radius) return;
      const column = Math.floor(x / grid.cellWidth), row = y / CELL_HEIGHT;
      grid.put(column, row, i % 2 ? "o" : "O", .85, true);
      grid.put(column - 1, row, "(", .4, true);
      grid.put(column + 1, row, ")", .4, true);
    });
  };
};

// Long-exposure star trails around the pole, above the curve of the Earth.
export const starWheel: SceneFactory = (grid) => {
  const cx = grid.width / 2, cy = grid.height * .4, earthRadius = grid.width * 1.15, earthY = grid.height * .83 + earthRadius;
  const trailLight = (x: number, y: number) => {
    const radius = Math.hypot(x, y), ring = Math.floor(radius / 11.5), angle = Math.atan2(y, x);
    let light = 0;
    for (let star = 0; star < 3; star++) {
      const brightness = .16 + .84 * hash(ring, star + 3) ** 3, length = .35 + .75 * hash(ring, star + 13);
      const behind = (((hash(ring, star + 23) * TAU + grid.time * .045 - angle) % TAU) + TAU) % TAU;
      if (behind < length) light = Math.max(light, brightness * (1 - behind / length) ** 1.4);
    }
    return light * smooth(4, 30, radius) * 1.05;
  };
  return () => {
    for (let row = 0; row < grid.rows; row++) for (let column = 0; column < grid.columns; column++) {
      const x = grid.centerX(column) - cx, y = grid.centerY(row), depth = earthRadius - Math.hypot(x, y - earthY);
      if (depth > 0) {
        const city = hash(column, row) > .985 ? .3 * (.5 + .5 * Math.sin(grid.time + column)) : 0;
        const light = clamp(Math.exp(-depth / 15) * .85 + .16 * Math.exp(-depth / 80) * noise(column * .2, row * .5) + city);
        if (light > .05) grid.put(column, row, shadeChar(light), light);
        continue;
      }
      const light = clamp(trailLight(x, y - cy) + .13 * Math.exp(depth / 46));
      if (light <= .05) continue;
      grid.put(column, row, light > .8 ? "@" : light > .24 ? strokeChar(cy - y, x) : light > .13 ? ":" : ".", light);
    }
    const column = Math.floor(cx / grid.cellWidth), row = cy / CELL_HEIGHT;
    grid.put(column, row, "*", 1);
    grid.put(column - 1, row, "-", .6);
    grid.put(column + 1, row, "-", .6);
  };
};

interface Band { radius: number; width: number; turn: [number, number, number]; ticks?: number; strength?: number }

// Points of a flat ring band turned in space, drawn nearest-first through a depth buffer.
function drawBand(grid: AsciiGrid, depth: Float32Array, cx: number, cy: number, size: number, band: Band): void {
  const [ax, ay, az] = band.turn, strength = band.strength ?? 1;
  const cosX = Math.cos(ax), sinX = Math.sin(ax), cosY = Math.cos(ay), sinY = Math.sin(ay), cosZ = Math.cos(az), sinZ = Math.sin(az);
  const turn = (x: number, y: number, z: number) => {
    const y1 = y * cosX - z * sinX, z1 = y * sinX + z * cosX, x2 = x * cosY + z1 * sinY;
    return { x: x2 * cosZ - y1 * sinZ, y: x2 * sinZ + y1 * cosZ, z: -x * sinY + z1 * cosY };
  };
  const around = Math.ceil(band.radius * size * TAU / 3.2), across = Math.max(3, Math.ceil(band.width * size / 4));
  for (let i = 0; i < around; i++) {
    const angle = i / around * TAU, cos = Math.cos(angle), sin = Math.sin(angle), normal = turn(cos, 0, sin);
    const facing = Math.max(0, normal.x * -.5 + normal.y * -.6 + normal.z * .55), away = Math.max(0, -(normal.x * -.5 + normal.y * -.6 + normal.z * .55));
    const tick = band.ticks !== undefined && (i / around * band.ticks) % 1 < .16;
    for (let j = 0; j < across; j++) {
      const point = turn(cos * band.radius, (j / (across - 1) - .5) * band.width, sin * band.radius);
      const column = Math.floor((cx + point.x * size) / grid.cellWidth), row = Math.floor((cy + point.y * size) / CELL_HEIGHT);
      if (column < 0 || row < 0 || column >= grid.columns || row >= grid.rows) continue;
      const cell = row * grid.columns + column;
      if (point.z < depth[cell]) continue;
      depth[cell] = point.z;
      const front = point.z > 0;
      const light = clamp((.2 + .72 * (front ? facing : away)) * (front ? 1 : .5) * strength * (tick ? .25 : 1), .06, 1);
      grid.set(cell, shadeChar(light), light, true);
    }
  }
}

export const celestialSphere: SceneFactory = (grid) => {
  const size = Math.min(grid.height * .33, grid.width * .28), cx = grid.width / 2, cy = grid.height * .44, quarter = Math.PI / 2;
  const depth = new Float32Array(grid.columns * grid.rows);
  return () => {
    grid.stars(95, grid.rows, .45);
    depth.fill(-9);
    const spin = grid.time * .16;
    const bands: Band[] = [
      { radius: 1.12, width: .1, turn: [.05, 0, 0], strength: .75 },
      { radius: 1.1, width: .075, turn: [quarter, 0, 0], strength: .7 },
      { radius: 1, width: .07, turn: [.35, spin, .41] },
      { radius: 1, width: .07, turn: [quarter, spin, .41] },
      { radius: 1, width: .07, turn: [quarter, spin + quarter, .41] },
      { radius: .98, width: .17, turn: [.62, spin + .6, .41], ticks: 24, strength: 1.1 },
    ];
    for (const band of bands) drawBand(grid, depth, cx, cy, size, band);
    grid.disc(cx, cy, size * .2, (u, v, column, row) => {
      const cell = row * grid.columns + column;
      if (depth[cell] > 0) return;
      const longitude = Math.asin(clamp(u / Math.sqrt(1.001 - v * v), -1, 1));
      const land = smooth(.4, .6, noise(longitude * 1.6 + grid.time * .5, v * 2.4 + 3));
      const light = clamp((-u * .5 - v * .55 + Math.sqrt(1 - u * u - v * v) * .62) * (.55 + .6 * land) + .08);
      grid.set(cell, shadeChar(light), light, true);
    });
  };
};
