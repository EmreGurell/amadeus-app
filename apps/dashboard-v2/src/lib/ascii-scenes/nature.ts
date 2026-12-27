import { CELL_HEIGHT, clamp, hash, layeredNoise, noise, shadeChar, smooth, type SceneFactory } from "./grid";

export const nightSea: SceneFactory = (grid) => {
  const { width, height } = grid;
  const horizon = height * .47, moon = Math.min(height * .14, width * .13), cx = width / 2, moonY = horizon - moon * 1.25;
  const skyLight = (x: number, y: number, column: number, row: number) => {
    const u = (x - cx) / moon, v = (y - moonY) / moon, distance = Math.hypot(u, v);
    if (distance >= 1) return .17 * Math.exp(-(distance - 1) * 1.5) * (.6 + .8 * noise(x * .01 + grid.time * .05, y * .05));
    grid.wipe(column, row);
    return .98 - .5 * smooth(.42, .66, layeredNoise(u * 1.7 + 4, v * 1.7 + 2)) - .18 * distance;
  };
  const waterLight = (x: number, y: number) => {
    const near = (y - horizon) / (height - horizon), distance = 1 / (near + .05);
    const wx = (x - cx) * distance * .0032, wz = distance * 2.3 + grid.time * .5;
    const swell = Math.sin(wz * 2.4 + noise(wx * 1.3, wz * .6) * 5) * .5 + .5;
    const wave = swell * .55 + noise(wx * 3.4 + grid.time * .12, wz * 2.6) * .45;
    const reflection = Math.exp(-(((x - cx) / (moon * (.45 + near * 1.8))) ** 2));
    return wave ** 2.3 * (.3 + .2 * near) + reflection * wave ** 1.8 * 1.35 - .02;
  };
  return () => {
    grid.stars(130, grid.rows * .45, .42);
    grid.shade((x, y, column, row) => clamp(y < horizon ? skyLight(x, y, column, row) : waterLight(x, y)));
  };
};

const RIDGES = 5;

export const mistyMountains: SceneFactory = (grid) => {
  const { width, height, columns } = grid;
  const moon = Math.min(height * .1, width * .1), tops = Array.from({ length: RIDGES }, () => new Float32Array(columns));
  // Nearer ridges slide past faster.
  const drift = (ridge: number) => grid.time * (2 + ridge * ridge * 1.6);
  const updateRidges = () => tops.forEach((top, ridge) => {
    for (let column = 0; column < columns; column++) {
      const u = (column * grid.cellWidth + drift(ridge)) * (.0052 - ridge * .0006) + ridge * 37;
      const crest = 1 - Math.abs(noise(u, ridge) * 2 - 1);
      const profile = crest * .62 + noise(u * 2.7, ridge + 5) * .26 + noise(u * 7, ridge + 9) * .1;
      top[column] = height * (.41 + ridge * .135) - profile * height * (.25 - ridge * .018);
    }
  });
  return () => {
    grid.stars(140, grid.rows * .4, .4);
    updateRidges();
    grid.shade((x, y, column, row) => {
      for (let ridge = RIDGES - 1; ridge >= 0; ridge--) {
        const below = (y - tops[ridge][column]) / (height * .2);
        if (below < 0) continue;
        grid.wipe(column, row);
        const rock = noise(column * .23 + drift(ridge) * .032 + ridge * 9, row * .42);
        const mist = layeredNoise(x * .004 - grid.time * .07 + ridge * 3, y * .013) * smooth(.25, 1.1, below);
        return clamp((.8 - ridge * .06) * Math.exp(-below * 3.4) * (.55 + .65 * rock) + mist * .27 * (1 - ridge * .13));
      }
      const distance = Math.hypot(x - width / 2, y - height * .25) / moon;
      if (distance >= 1) return .16 * Math.exp(-(distance - 1) * .9);
      grid.wipe(column, row);
      return .92 - .25 * layeredNoise(x * .03, y * .03);
    });
  };
};

const CURTAINS = 3;

export const aurora: SceneFactory = (grid) => {
  const { height, columns, rows } = grid;
  const treeTops = Array.from({ length: columns }, (_, column) => {
    const ground = noise(column * .05, 4) * height * .07 + height * .035, fromTrunk = Math.abs((column % 7) - 3) / 3;
    return height - ground - (1 - fromTrunk) * (22 + hash(Math.floor(column / 7), 2) * 34);
  });
  const curtainAt = (curtain: number, column: number) => {
    const x = column * grid.cellWidth, t = grid.time;
    const fold = .5 + .27 * Math.sin(x * .0071 + t * .21 + curtain * 2.3) + .23 * Math.sin(x * .0123 - t * .16 + curtain * 4.1);
    return {
      bottom: height * (.42 + curtain * .13) + Math.sin(x * .0046 + t * .17 + curtain * 2) * height * .085 + (fold - .5) * height * .15,
      strength: (.22 + .72 * noise(x * .032 + t * .32 + curtain * 7, t * .12)) * smooth(.18, .62, noise(x * .0035 - t * .045 + curtain * 5, curtain + t * .03)),
      reach: height * (.2 + .26 * fold),
    };
  };
  return () => {
    grid.stars(90, rows * .85, .42);
    for (let column = 0; column < columns; column++) {
      const curtains = Array.from({ length: CURTAINS }, (_, curtain) => curtainAt(curtain, column));
      const firstTreeRow = Math.max(0, Math.floor(treeTops[column] / CELL_HEIGHT));
      for (let row = 0; row < firstTreeRow; row++) {
        let light = 0;
        for (const { bottom, strength, reach } of curtains) {
          const above = bottom - grid.centerY(row);
          if (above > 0) light += strength * Math.exp(-above / reach * 1.9) * smooth(0, 14, above);
        }
        light = clamp(light * .95);
        if (light > .06) grid.put(column, row, shadeChar(light), light, true);
      }
      for (let row = firstTreeRow; row < rows; row++) {
        grid.replace(column, row, row === firstTreeRow ? "^" : hash(column, row) > .45 ? "|" : ":", .2);
      }
    }
  };
};

export const silk: SceneFactory = (grid) => () => {
  const t = grid.time * .13;
  grid.shade((x, y) => {
    let u = (x - grid.width / 2) * .0034, v = (y - grid.height / 2) * .0042;
    for (let i = 1; i < 4; i++) {
      const nextU = u + .62 / i * Math.sin(i * 1.5 * v + t * 1.1 + i * 1.7) + .3;
      v += .62 / i * Math.sin(i * 1.4 * u - t + i * 2.3);
      u = nextU;
    }
    const along = u * 3.1 + v * 2.3, fold = .5 + .5 * Math.sin(along * 2), sheen = .5 + .5 * Math.sin(along * .55 + v * 1.6 + t);
    return clamp((fold ** 3 * .85 + .1 * fold) * (.16 + .84 * sheen));
  });
};
