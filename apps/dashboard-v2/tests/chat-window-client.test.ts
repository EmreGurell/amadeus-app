import { beginChatWindowActivity, chatWindowOwner, promoteChatWindowScope, requestChatWindowDetach,
  rollbackChatWindowDetach, onChatWindowTransition, isChatWindowCursorOutside, setChatWindowBusy, beginChatWindowTurnActivity, claimReturnedChatWindowSeed, acknowledgeReturnedChatWindowSeed } from '@/lib/chat-window-client';
const mocks=vi.hoisted(()=>({invoke:vi.fn(),listen:vi.fn(),label:'main',cursor:vi.fn(),origin:vi.fn(),size:vi.fn()}));
vi.mock('@tauri-apps/api/core',()=>({invoke:mocks.invoke}));
vi.mock('@tauri-apps/api/window',()=>({getCurrentWindow:()=>({label:mocks.label,innerPosition:mocks.origin,innerSize:mocks.size}),cursorPosition:mocks.cursor}));
vi.mock('@tauri-apps/api/event',()=>({listen:mocks.listen}));
beforeEach(()=>{
 Object.defineProperty(window,'__TAURI_INTERNALS__',{value:{},configurable:true}); mocks.label='main';mocks.cursor.mockResolvedValue({x:100,y:100});mocks.origin.mockResolvedValue({x:0,y:0});mocks.size.mockResolvedValue({width:900,height:700});
 mocks.invoke.mockReset().mockImplementation(async(command:string)=>command==='chat_window_register'?{owner:{label:'main',epoch:4}}:{label:'main',epoch:4});
 mocks.listen.mockReset().mockResolvedValue(()=>{});
});
afterEach(()=>{delete (window as unknown as Record<string,unknown>).__TAURI_INTERNALS__;});
it('holds a native epoch activity until its idempotent release',async()=>{
 const release=await beginChatWindowActivity('session:1','turn-1');
 expect(mocks.invoke).toHaveBeenCalledWith('chat_window_activity_begin',{scopeKey:'session:1',epoch:4,activityId:'turn-1'});
 await release();await release();
 expect(mocks.invoke.mock.calls.filter(([name])=>name==='chat_window_activity_end')).toHaveLength(1);
});
it('refuses a stale main view whose chat belongs to a child',async()=>{
 mocks.invoke.mockResolvedValue({owner:{label:'chat-child',epoch:5}});
 await expect(beginChatWindowActivity('session:1')).rejects.toThrow('başka bir pencerede');
 expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_activity_begin')).toBe(false);
});
it('a child obtains its lease without registering an arbitrary new main scope',async()=>{
 mocks.label='chat-child'; mocks.invoke.mockResolvedValue({label:'chat-child',epoch:5});
 await beginChatWindowActivity('session:1','turn-child');
 expect(mocks.invoke).not.toHaveBeenCalledWith('chat_window_register',expect.anything());
 expect(mocks.invoke).toHaveBeenCalledWith('chat_window_activity_begin',{scopeKey:'session:1',epoch:5,activityId:'turn-child'});
});
it('preserves the original busy token while requesting draft promotion',async()=>{
 await promoteChatWindowScope('draft:1','session:2');
 expect(mocks.invoke).toHaveBeenCalledWith('chat_window_promote',{from:'draft:1',to:'session:2',epoch:4});
});
it('never rolls back a committed child owner',async()=>{
 mocks.invoke.mockResolvedValue({label:'chat-child',epoch:5});
 await rollbackChatWindowDetach('session:1');
 expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_rollback')).toBe(false);
});
it('returns queued detach without cancelling any stream',async()=>{
 mocks.invoke.mockImplementation(async(name:string)=>name==='chat_window_register'?{owner:{label:'main',epoch:4}}:{kind:'queued'});
 expect(await requestChatWindowDetach('session:1')).toEqual({kind:'queued'});
 expect(mocks.invoke.mock.calls.some(([name])=>/cancel|stop/.test(name))).toBe(false);
});
it('verifies native ownership before forwarding a committed event',async()=>{
 let receive!:(event:{payload:unknown})=>void;
 mocks.listen.mockImplementation(async(_name,handler)=>{receive=handler;return()=>{};});
 const handler=vi.fn();await onChatWindowTransition(handler);
 mocks.invoke.mockResolvedValue({label:'main',epoch:4});
 receive({payload:{kind:'committed',scopeKey:'session:1',child:'chat-child',epoch:5}});
 await Promise.resolve();await Promise.resolve();expect(handler).not.toHaveBeenCalled();
 mocks.invoke.mockResolvedValue({label:'chat-child',epoch:5});
 receive({payload:{kind:'committed',scopeKey:'session:1',child:'chat-child',epoch:5}});
 await vi.waitFor(()=>expect(handler).toHaveBeenCalledOnce());
});
it('keeps ordinary browser fixtures independent of native IPC',async()=>{
 delete (window as unknown as Record<string,unknown>).__TAURI_INTERNALS__;
 expect(await chatWindowOwner('draft:1')).toEqual({label:'main',epoch:0});
 const release=await beginChatWindowActivity('draft:1');await release();expect(mocks.invoke).not.toHaveBeenCalled();
});

it('uses native physical desktop coordinates for multi-monitor drag release',async()=>{
 mocks.origin.mockResolvedValue({x:-1600,y:100});mocks.size.mockResolvedValue({width:1200,height:800});
 mocks.cursor.mockResolvedValue({x:-800,y:400});expect(await isChatWindowCursorOutside()).toBe(false);
 mocks.cursor.mockResolvedValue({x:-399,y:400});expect(await isChatWindowCursorOutside()).toBe(true);
 mocks.cursor.mockRejectedValue(new Error('unavailable'));expect(await isChatWindowCursorOutside()).toBe(false);
});

it('holds the registered queue parent until the last continuation lease is acquired',async()=>{
 let unblock!:()=>void;const gate=new Promise<void>((resolve)=>{unblock=resolve;});
 mocks.invoke.mockImplementation(async(name:string,args:Record<string,unknown>)=>{
  if(name==='chat_window_register')return {owner:{label:'main',epoch:4}};
  if(name==='chat_window_activity_begin'&&args.continuationOf)await gate;
 });
 setChatWindowBusy('session:queue',true,'queue');
 await vi.waitFor(()=>expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_activity_begin')).toBe(true));
 const continuation=beginChatWindowTurnActivity('session:queue',true);
 setChatWindowBusy('session:queue',false,'queue');
 await vi.waitFor(()=>expect(mocks.invoke.mock.calls.some(([name,args])=>name==='chat_window_activity_begin'&&args.continuationOf)).toBe(true));
 expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_activity_end')).toBe(false);
 unblock();const release=await continuation;
 await vi.waitFor(()=>expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_activity_end')).toBe(true));
 await release();
});
it('moves the queue continuation parent together with a promoted draft scope',async()=>{
 setChatWindowBusy('draft:queue',true,'queue');
 await vi.waitFor(()=>expect(mocks.invoke.mock.calls.some(([name])=>name==='chat_window_activity_begin')).toBe(true));
 await promoteChatWindowScope('draft:queue','session:promoted');
 const release=await beginChatWindowTurnActivity('session:promoted',true);
 expect(mocks.invoke).toHaveBeenCalledWith('chat_window_activity_begin',expect.objectContaining({scopeKey:'session:promoted',continuationOf:expect.stringMatching(/^view-queue-/)}));
 setChatWindowBusy('draft:queue',false,'queue');setChatWindowBusy('session:promoted',false,'queue');await release();
});

it('keeps return claims retryable and binds restore ACK to the original event epoch',async()=>{
 mocks.invoke.mockImplementation(async(name:string)=>name==='chat_window_owner'?{label:'main',epoch:9}:{fixture:'seed'});
 await claimReturnedChatWindowSeed('session:1',7);
 await claimReturnedChatWindowSeed('session:1',7);
 expect(mocks.invoke.mock.calls.filter(([name,args])=>name==='chat_window_claim_returned'&&args.epoch===7)).toHaveLength(2);
 const lookups=mocks.invoke.mock.calls.filter(([name])=>name==='chat_window_owner').length;
 await acknowledgeReturnedChatWindowSeed('session:1',7);
 expect(mocks.invoke).toHaveBeenCalledWith('chat_window_ack_returned',{scopeKey:'session:1',epoch:7});
 expect(mocks.invoke.mock.calls.filter(([name])=>name==='chat_window_owner')).toHaveLength(lookups);
});
