// Draws a character in real 3D with one WebGL2 fragment shader and no library: the solids of bot-character-model.ts are
// distance fields, so they melt into each other, throw soft shadows and can be turned. One hidden canvas draws for the
// whole app; what it made is copied into ordinary canvases and pictures.
import type { BotCharacter } from "@/lib/bot-character";
import { characterModel, FRAME, MAX_SOLIDS, packSolids, STILL, type CharacterModel, type CharacterPose } from "@/lib/bot-character-model";
import { t } from "@amadeus/chat-core/i18n";

const VERTEX = `#version 300 es
in vec2 a; out vec2 v; void main(){ v=a; gl_Position=vec4(a,0.,1.); }`;
const FRAGMENT = `#version 300 es
precision highp float;
#define FRAME ${FRAME.toFixed(3)}
#define MAX ${MAX_SOLIDS}
in vec2 v; out vec4 o;
uniform int uCount, uBase;
uniform vec4 uP[MAX*4];      // four per solid, as packSolids() lays them out
uniform vec3 uCol[7];        // linear, in the order of COLOR
uniform vec4 uEye;           // gap, y, half width, half height
uniform vec4 uEye2;          // style, tilt, open, glow
uniform vec4 uMouth;         // style, y, size, -
uniform vec4 uCheek;         // on, x, y, radius
uniform vec4 uBelly;         // on, y, half width, half height
uniform vec2 uLook;
uniform vec3 uView;          // scale, offX, offY
uniform vec2 uTurn;
uniform vec2 uMove;           // lift, stretch

mat2 rot(float a){ float c=cos(a), s=sin(a); return mat2(c,s,-s,c); }
float norm(vec3 q, float n){ return pow(pow(q.x,n)+pow(q.y,n)+pow(q.z,n), 1./n); }
float blob(vec3 p, vec3 r, float n, float taper){
  float s = 1.-taper*clamp(p.y/r.y,-1.,1.); r.xz*=s;
  vec3 q=abs(p)/r+1e-5; if(n<2.) q=sqrt(q*q+.012); // a pointed blob without creases
  float f=norm(q,n);
  vec3 g=pow(q/f,vec3(n-1.))/r; return (f-1.)/length(g);
}
float cone(vec3 p, float r1, float r2, float h){
  vec2 q=vec2(length(p.xz),p.y); float b=(r1-r2)/h, a=sqrt(max(0.,1.-b*b)), k=dot(q,vec2(-b,a));
  if(k<0.) return length(q)-r1; if(k>a*h) return length(q-vec2(0.,h))-r2; return dot(q,vec2(a,b))-r1;
}
float arc(vec3 p, float R, float r, float half_){ // upper part of a ring in the xy plane
  if(half_>.5 && p.y<0.){ return length(vec3(abs(p.x)-R,p.y,p.z))-r; }
  return length(vec2(length(p.xy)-R,p.z))-r;
}
float part(int i, vec3 p){
  vec4 a=uP[i*4], b=uP[i*4+1], c=uP[i*4+2], d=uP[i*4+3];
  if(d.y>.5) p.x=abs(p.x);
  p-=a.yzw; p.xy=rot(c.z)*p.xy; p.yz=rot(c.x)*p.yz; p.xz=rot(c.y)*p.xz;
  int t=int(a.x+.5);
  if(t==0) return blob(p,b.xyz,b.w,d.z);
  if(t==1){ float f=b.w; p.z/=f; return cone(p,b.x,b.y,b.z)*min(1.,f); }
  return arc(p,b.x,b.y,b.z);
}
float smin(float a, float b, float k, out float h){
  if(k<.002){ h=step(b,a); return min(a,b); }
  h=clamp(.5+.5*(a-b)/k,0.,1.); return mix(a,b,h)-k*h*(1.-h);
}
float base(vec3 p){ float d=1e3,h; for(int i=0;i<uBase;i++) d=smin(d,part(i,p),uP[i*4+2].w,h); return d; }

float capsule(vec2 p, vec2 s){ float r=min(s.x,s.y); vec2 q=abs(p)-(s-r); return length(max(q,0.))+min(max(q.x,q.y),0.)-r; }
float curve(vec2 p, float w, float bend, float r){ // a parabola-like stroke
  p.x=abs(p.x); float best=1e3; vec2 last=vec2(0.,0.);
  for(int i=1;i<=7;i++){ float x=w*float(i)/7.; vec2 q=vec2(x,bend*(x*x)/(w*w)); vec2 e=q-last,m=p-last; best=min(best,length(m-e*clamp(dot(m,e)/dot(e,e),0.,1.))); last=q; }
  return best-r;
}
// Outlines of the face, seen from the front.
float eyeOutline(vec2 p, out float pupil){
  float side=sign(p.x); pupil=1e3; p.x=abs(p.x)-uEye.x; p.y-=uEye.y; p.xy=rot(uEye2.y)*p.xy;
  vec2 s=uEye.zw; int st=int(uEye2.x+.5); float open=uEye2.z;
  p.x-=side*uLook.x*.035*(st==1?0.:1.); p.y-=uLook.y*.03*(st==1?0.:1.);
  if(st==2) return curve(p-vec2(0.,s.y*.45),s.x*1.35,-s.y*.95,s.x*.36);        // laughing
  if(st==3) return curve(p+vec2(0.,s.y*.1),s.x*1.35,s.y*.5,s.x*.34);            // asleep
  if(st==4 && side>0.) return curve(p-vec2(0.,s.y*.3),s.x*1.35,-s.y*.8,s.x*.36); // winking
  if(st==1){ float r=s.y*1.02; pupil=length((p-vec2(side*uLook.x*r*.3,uLook.y*r*.3))/vec2(1.,max(open,.12)))-r*.56; pupil*=max(open,.12); return capsule(p,vec2(r,r*max(open,.1))); }
  return capsule(p,vec2(s.x,max(s.y*open,s.x*.35)));
}
float mouthOutline(vec2 p, out float tongue){
  tongue=1e3; p.y-=uMouth.y; float s=uMouth.z; int m=int(uMouth.x+.5);
  if(m==1) return curve(p+vec2(0.,s*.3),s,s*.62,s*.17);
  if(m==2){ vec2 q=vec2(abs(p.x)-s*.52,p.y); return min(curve(q+vec2(0.,s*.34),s*.52,s*.42,s*.15), 1e3); }
  if(m==3){ vec2 q=p-vec2(0.,s*.35); float d=max(length(q)-s*1.02, q.y)-.012; tongue=max(length(q+vec2(0.,s*1.05))-s*.62,d+.012); return d; }
  if(m==4) return capsule(p,vec2(s*.8,s*.17));
  if(m==5) return curve(p-vec2(0.,s*.3),s*.9,-s*.55,s*.17);
  if(m==6) return length(p/vec2(.85,1.))-s*.5;
  return 1e3;
}
float feature(float d2, float db, float z, float h){ // a rounded inlay standing h above the surface
  float r=h*.8; vec2 w=vec2(max(d2,-z)+r, abs(db)-h+r); return length(max(w,0.))+min(max(w.x,w.y),0.)-r;
}
float dist(vec3 p){
  float d=1e3,h; float db=1e3;
  for(int i=0;i<uCount;i++){ d=smin(d,part(i,p),uP[i*4+2].w,h); if(i==uBase-1) db=d; }
  if(db<.12 && p.z>0.){
    float pu,to; float e=eyeOutline(p.xy,pu); d=min(d,feature(e,db,p.z,.022)); if(pu<1.) d=min(d,feature(pu,db,p.z,.036));
    float m=mouthOutline(p.xy,to); d=min(d,feature(m,db,p.z,.016));
  }
  return d;
}
void surface(vec3 p, out vec3 col, out float gloss, out float glow){
  float d=1e3,h,db=1e3; col=uCol[0]; gloss=0.; glow=0.;
  for(int i=0;i<uCount;i++){ vec4 q=uP[i*4+3]; float e=part(i,p); 
    float k=uP[i*4+2].w; float n=smin(d,e,k,h); 
    float hc = q.x<.5 ? h : smoothstep(-.006,.006,d-e+ (k>.01? k*.25:0.));
    d=n; col=mix(col,uCol[int(q.x+.5)],hc); gloss=mix(gloss,q.w,hc); if(i==uBase-1) db=d; }
  if(db<.12 && p.z>0.){
    if(uBelly.x>.5){ float c=length((p.xy-vec2(0.,uBelly.y))/uBelly.zw); col=mix(col,uCol[1],smoothstep(1.012,.988,c)*step(d,db+.004)*(1.-step(.5,abs(d-db)*100.))); }
    if(uCheek.x>.5){ float c=length((vec2(abs(p.x)-uCheek.y,p.y-uCheek.z))/vec2(1.25,1.)); col=mix(col,uCol[5],.6*smoothstep(uCheek.w,uCheek.w*.25,c)*step(d,db+.004)); }
    float pu,to; float e=eyeOutline(p.xy,pu); float aa=.004;
    float eye=smoothstep(aa,-aa,e-.002)*step(-.03,db); int st=int(uEye2.x+.5);
    vec3 ec= st==1? vec3(.97,.95,.93): uCol[4];
    if(eye>.0 && db>d-.05 && db<.05){ col=mix(col,ec,eye); gloss=mix(gloss,.1,eye); glow=eye*uEye2.w; }
    if(pu<1.){ float q=smoothstep(aa,-aa,pu-.002); col=mix(col,uCol[4],q); gloss=mix(gloss,.15,q); }
    float m=smoothstep(aa,-aa,mouthOutline(p.xy,to)-.002); if(db<.03){ col=mix(col,uEye2.w>.0?uCol[4]:uCol[4]*.55,m); glow=max(glow,m*uEye2.w); if(to<1.) col=mix(col,vec3(.93,.17,.25),smoothstep(aa,-aa,to)); }
  }
}
// A loop, so that a compiler that unrolls calls (Direct3D's) meets dist() here only once.
vec3 normal(vec3 p){ vec3 n=vec3(0.); for(int i=0;i<4;i++){ vec3 e=.5773*(2.*vec3(float(((i+3)>>1)&1),float((i>>1)&1),float(i&1))-1.); n+=e*dist(p+e*.0016); } return normalize(n); }
float ao(vec3 p, vec3 n){ float s=0.,w=1.; for(int i=1;i<=5;i++){ float h=.045*float(i)*float(i)*.6+.01; s+=(h-dist(p+n*h))*w; w*=.62; } return clamp(1.-1.5*s,0.,1.); }
float shadow(vec3 p, vec3 l){ float r=1.,t=.03; for(int i=0;i<22;i++){ float d=dist(p+l*t); r=min(r,.5+.5*d/(.16*t)); if(r<0.) break; t+=clamp(d,.03,.18); if(t>2.4) break; } r=clamp(r,0.,1.); return r*r*(3.-2.*r); }
void main(){
  vec2 q=(v*FRAME-uView.yz)/uView.x; q.y=(q.y+1.5-uMove.x)/uMove.y-1.5;
  float cam=9.; vec3 ro=vec3(0.,0.,cam), rd=normalize(vec3(q,0.)-ro);
   mat2 ry=rot(uTurn.x), rx=rot(uTurn.y);
  ro.yz=rx*ro.yz; rd.yz=rx*rd.yz; ro.xz=ry*ro.xz; rd.xz=ry*rd.xz;
  float t=cam-2.4; bool hit=false;
  for(int i=0;i<110;i++){ float d=dist(ro+rd*t); if(d<.0012){ hit=true; break; } t+=d*.82; if(t>cam+2.4) break; }
  if(!hit){ o=vec4(0.); return; }
  vec3 p=ro+rd*t, n=normal(p); vec3 col; float gloss,glow; surface(p,col,gloss,glow);
  // The lights stay with the viewer while the character turns.
  vec3 nv=n; nv.xz=nv.xz*ry; nv.yz=nv.yz*rx; // inverse turns
  vec3 lv=normalize(vec3(-.42,.78,.62)), l=lv; l.yz=rx*l.yz; l.xz=ry*l.xz;
  float a=ao(p,n), sh=shadow(p+n*.012,l);
  float key=clamp((dot(nv,lv)+.28)/1.28,0.,1.); key=key*key*(1.6-.6*key)*mix(.35,1.,sh);
  float up=nv.y*.5+.5;
  vec3 warm=pow(col,vec3(1.12))*vec3(1.,.80,.93);                 // deeper and pinker where light is scarce
  vec3 alb=mix(warm,col,smoothstep(.05,.75,key));
  vec3 sky=mix(vec3(.62,.38,.72),vec3(.96,.97,1.05),smoothstep(0.,.9,up));
  vec3 c=alb*(sky*.52*mix(.45,1.,a)+vec3(1.04,1.,.95)*key*.78);
  float edge=pow(1.-clamp(nv.z,0.,1.),2.4);
  c+=edge*clamp(dot(nv.xy,normalize(vec2(.75,-.65))),0.,1.)*vec3(1.,.42,.86)*(.10*(1.-gloss)+.34*col)*a;  // pink bounce, lower right
  c+=edge*clamp(dot(nv.xy,normalize(vec2(-.5,.85))),0.,1.)*vec3(1.,.97,.92)*(.05*(1.-gloss)+.22*col);        // pale rim, upper left
  vec3 hv=normalize(lv+vec3(0.,0.,1.)); float nh=max(dot(nv,hv),0.);
  c+=(pow(nh,18.)*.055*(1.-gloss)+gloss*(pow(nh,70.)*.4+pow(nh,14.)*.012))*mix(.4,1.,sh);
  c=mix(c,col*1.15,glow);
  c=mix(c,1.-exp(-(c-.7)/.3)*.3,step(.7,c));
  o=vec4(pow(clamp(c,0.,1.),vec3(1./2.2)),1.);
}`;

const UNIFORMS = ["uCount", "uBase", "uP", "uCol", "uEye", "uEye2", "uMouth", "uCheek", "uBelly", "uLook", "uView", "uTurn", "uMove"] as const;
const EYES = { bead: 0, big: 1, laugh: 2, sleepy: 3, wink: 4 } as const;
const MOUTHS = { none: 0, smile: 1, cat: 2, laugh: 3, flat: 4, sad: 5, open: 6 } as const;
/** Largest picture, drawn at twice its size and scaled down for smooth edges. */
export const MAX_PICTURE = 512;
const SIDE = MAX_PICTURE * 2;
const STEM = "#4a3a44";
const GLOW = "#6ff0ff";

interface Drawer { canvas: HTMLCanvasElement; gl: WebGL2RenderingContext; at: Record<typeof UNIFORMS[number], WebGLUniformLocation | null> }
let drawer: Drawer | null | undefined;

function start(): Drawer | null {
  const canvas = document.createElement("canvas");
  canvas.width = SIDE;
  canvas.height = SIDE;
  const gl = canvas.getContext("webgl2", { antialias: false, depth: false });
  if (!gl) return null;
  const program = gl.createProgram();
  for (const [kind, source] of [[gl.VERTEX_SHADER, VERTEX], [gl.FRAGMENT_SHADER, FRAGMENT]] as const) {
    const shader = gl.createShader(kind)!;
    gl.shaderSource(shader, source);
    gl.compileShader(shader);
    gl.attachShader(program, shader);
    if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS) && !gl.isContextLost()) console.warn("Karakter çizimi derlenemedi:", gl.getShaderInfoLog(shader));
  }
  gl.linkProgram(program);
  if (!gl.getProgramParameter(program, gl.LINK_STATUS)) return null;
  gl.useProgram(program);
  gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
  gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
  const corner = gl.getAttribLocation(program, "a");
  gl.enableVertexAttribArray(corner);
  gl.vertexAttribPointer(corner, 2, gl.FLOAT, false, 0, 0);
  // The graphics driver may take the context away (sleep, a new driver); the next picture then starts afresh.
  canvas.addEventListener("webglcontextlost", () => { drawer = undefined; });
  return { canvas, gl, at: Object.fromEntries(UNIFORMS.map((name) => [name, gl.getUniformLocation(program, name)])) as Drawer["at"] };
}

function currentDrawer(): Drawer | null {
  if (drawer === undefined || drawer?.gl.isContextLost()) drawer = start();
  return drawer ?? null;
}

const channels = (hex: string) => [1, 3, 5].map((from) => parseInt(hex.slice(from, from + 2), 16));
/** Never quite black: light and shadow would not show on it. */
const lifted = (hex: string) => `#${channels(hex).map((channel) => Math.round(44 + channel * (211 / 255)).toString(16).padStart(2, "0")).join("")}`;
const isDark = (hex: string) => Math.max(...channels(hex)) < 60;
const linear = (hex: string) => channels(hex).map((channel) => (channel / 255) ** 2.2);
/** Pink cheeks would not show on a pink or red body. */
function cheekColor(body: string): string {
  const [r, g, b] = channels(body) as [number, number, number];
  return r > 200 && g < 170 && b > 60 ? "#ffa24a" : "#ff5f7e";
}

const models = new WeakMap<BotCharacter, { model: CharacterModel; packed: Float32Array }>();
function modelOf(character: BotCharacter) {
  let known = models.get(character);
  if (!known) {
    const model = characterModel(character);
    known = { model, packed: packSolids(model) };
    models.set(character, known);
  }
  return known;
}

/** Draws onto `target`, filling it. False where there is no WebGL2; nothing is drawn then. */
export function drawCharacter(target: CanvasRenderingContext2D, character: BotCharacter, pose: CharacterPose = STILL): boolean {
  const made = currentDrawer();
  if (!made) return false;
  const { gl, at, canvas } = made;
  const { model, packed } = modelOf(character);
  const { eyes, mouth, extras, colors, view, body } = character;
  const px = target.canvas.width;
  const side = Math.min(SIDE, px * 2);
  gl.viewport(0, 0, side, side);
  gl.clear(gl.COLOR_BUFFER_BIT);
  gl.uniform1i(at.uCount, Math.min(MAX_SOLIDS, model.solids.length));
  gl.uniform1i(at.uBase, model.base);
  gl.uniform4fv(at.uP, packed);
  const visor = extras.includes("visor");
  gl.uniform3fv(at.uCol, [isDark(colors.body) ? lifted(colors.body) : colors.body, colors.second, colors.accent, colors.nose, visor ? GLOW : colors.eyes, cheekColor(colors.body), STEM].flatMap(linear));
  gl.uniform4f(at.uEye, eyes.gap, eyes.y, eyes.width, eyes.height);
  gl.uniform4f(at.uEye2, EYES[eyes.style], eyes.tilt * Math.PI / 180, pose.open, visor ? 1 : 0);
  gl.uniform4f(at.uMouth, MOUTHS[mouth.style], model.mouthY, mouth.size, 0);
  gl.uniform4f(at.uCheek, extras.includes("cheeks") ? 1 : 0, eyes.gap + 0.22, eyes.y - 0.24, 0.17);
  gl.uniform4f(at.uBelly, extras.includes("belly") ? 1 : 0, -0.78 * body.height, 0.62 * body.width, 0.52 * body.height);
  gl.uniform2f(at.uLook, pose.lookX, pose.lookY);
  gl.uniform3f(at.uView, model.scale, model.offsetX, model.offsetY);
  gl.uniform2f(at.uTurn, view.turn * Math.PI / 180 + pose.turn, view.tilt * Math.PI / 180 + pose.tilt);
  gl.uniform2f(at.uMove, pose.lift, pose.stretch);
  gl.drawArrays(gl.TRIANGLES, 0, 3);
  if (gl.isContextLost()) return false;
  target.clearRect(0, 0, px, px);
  target.imageSmoothingQuality = "high";
  target.drawImage(canvas, 0, SIDE - side, side, side, 0, 0, px, px);
  return true;
}

/** The still character on a canvas of its own; throws where it cannot be drawn. */
export function paintCharacter(character: BotCharacter, px: number): HTMLCanvasElement {
  const canvas = document.createElement("canvas");
  canvas.width = px;
  canvas.height = px;
  const context = canvas.getContext("2d");
  if (!context || !drawCharacter(context, character)) throw new Error(t("Karakter çizilemedi: bu bilgisayarda WebGL2 kullanılamıyor"));
  return canvas;
}

// A list draws the same few characters over and over, at one of these sizes.
const SIZES = [48, 96, 192, 384, MAX_PICTURE] as const;
const MAX_PICTURES = 240;
const pictures = new Map<string, string>();

const pictureKey = (character: BotCharacter, size: number): [px: number, key: string] => {
  const wanted = size * (globalThis.devicePixelRatio || 1);
  const px = SIZES.find((step) => step >= wanted * 0.95) ?? MAX_PICTURE;
  return [px, `${px}${JSON.stringify({ ...character, name: "" })}`];
};

/** The picture if it was drawn before. */
export const knownPicture = (character: BotCharacter, size: number): string | undefined => pictures.get(pictureKey(character, size)[1]);

/** The still character as a data URL, or null where it cannot be drawn. */
export function characterPicture(character: BotCharacter, size: number): string | null {
  const [px, key] = pictureKey(character, size);
  const known = pictures.get(key);
  if (known !== undefined) {
    pictures.delete(key);
    pictures.set(key, known);
    return known;
  }
  if (!currentDrawer()) return null;
  const picture = paintCharacter(character, px).toDataURL("image/png");
  pictures.set(key, picture);
  if (pictures.size > MAX_PICTURES) pictures.delete(pictures.keys().next().value!);
  return picture;
}

// Pictures are drawn one per task, so a long list appears bit by bit instead of holding the window up.
const waiting: (() => void)[] = [];
function next(): void {
  waiting.shift()?.();
  if (waiting.length > 0) setTimeout(next);
}
/** Runs `draw` when its turn comes; the result takes it off the queue. */
export function whenFree(draw: () => void): () => void {
  waiting.push(draw);
  if (waiting.length === 1) setTimeout(next);
  return () => { const at = waiting.indexOf(draw); if (at > 0) waiting.splice(at, 1); else if (at === 0) waiting[0] = () => {}; };
}
