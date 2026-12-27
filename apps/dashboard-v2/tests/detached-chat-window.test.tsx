import { StrictMode, act } from 'react';
import { createRoot } from 'react-dom/client';
import { DetachedChatWindow } from '@/components/app/detached-chat-window';
const mocks=vi.hoisted(()=>({claim:vi.fn(),ack:vi.fn(),close:vi.fn(),cancel:vi.fn(),listen:vi.fn(),snapshot:vi.fn(),restore:vi.fn(),chat:vi.fn(),reload:vi.fn()}));
vi.mock('@/components/app/chat-screen',()=>({ChatScreen:(props:Record<string,unknown>)=>{mocks.chat(props);return <div data-chat-only/>;}}));
vi.mock('@/components/app/quick-chat-auth-boundary',()=>({QuickChatAuthBoundary:({children}:{children:React.ReactNode})=><>{children}</>}));
vi.mock('@/components/app/confirm-dialog',()=>({ConfirmProvider:({children}:{children:React.ReactNode})=><>{children}</>}));
vi.mock('@/hooks/use-sidebar-data',()=>({useSidebarData:()=>({sessions:[],projects:[],reload:mocks.reload})}));
vi.mock('@/components/app/chat-projects',()=>({useChatProjects:()=>({chatProjects:[]})}));
vi.mock('@/lib/composer-transfer',()=>({restoreComposerTransferSeed:mocks.restore}));
vi.mock('@/lib/chat-window-client',()=>({acknowledgeChatWindowSeed:mocks.ack,cancelChatWindowClose:mocks.cancel,claimChatWindowSeed:mocks.claim,commitChatWindowClose:mocks.close,
 onChatWindowTransition:mocks.listen,readChatWindowSnapshot:mocks.snapshot}));
it('bootstraps a chat-only window once under StrictMode and returns its draft through the close handshake',async()=>{
 globalThis.IS_REACT_ACT_ENVIRONMENT=true; window.location.hash='#chat-window?nonce=opaque-nonce';
 const seed={version:1,scopeKey:'draft:1',scopeRevision:0,route:{page:'chat',sessionId:null,draftId:1},
 composer:{text:'draft text',skillIds:[],projectId:null,target:null,env:'local',approvalMode:'ask',planMode:false},attachments:[]};
 mocks.claim.mockResolvedValue(seed); mocks.restore.mockImplementation((value)=>value);
 mocks.ack.mockResolvedValue({kind:'committed',child:'chat-test',epoch:2});mocks.close.mockResolvedValue(undefined);mocks.cancel.mockResolvedValue(undefined);
 mocks.snapshot.mockReturnValue(seed); let listener!:(value:unknown)=>void;
 mocks.listen.mockImplementation(async(handler)=>{listener=handler;return()=>{};});
 const container=document.createElement('div');document.body.appendChild(container);const root=createRoot(container);
 await act(async()=>root.render(<StrictMode><DetachedChatWindow/></StrictMode>));
 expect(mocks.claim).toHaveBeenCalledExactlyOnceWith('opaque-nonce');expect(mocks.restore).toHaveBeenCalledOnce();
 expect(mocks.ack).toHaveBeenCalledExactlyOnceWith('draft:1');
 expect(container.querySelector('[data-chat-only]')).not.toBeNull();
 expect(container.querySelector('nav,aside')).toBeNull();
 expect(mocks.chat.mock.calls.at(-1)?.[0]).toMatchObject({sessionId:null,draftId:1,paneFocused:true});
 await act(async()=>mocks.chat.mock.calls.at(-1)?.[0].onResultContinue(12, 'sonuç'));
 expect(container.textContent).toContain('Bu işlem için ana Amadeus penceresini kullan.');
 await act(async()=>listener({kind:'closeSnapshot',scopeKey:'draft:1',epoch:2}));
 expect(mocks.close).toHaveBeenCalledWith(seed);
 mocks.snapshot.mockImplementation(()=>{throw new Error('paused queue');});
 await act(async()=>listener({kind:'closeSnapshot',scopeKey:'draft:1',epoch:2}));
 await act(async()=>{await new Promise((resolve)=>setTimeout(resolve,350));});
 expect(mocks.cancel).toHaveBeenCalledWith('draft:1');
 expect(container.textContent).toContain('Kapanış tamamlanamadı');
 await act(async()=>root.unmount());container.remove();window.location.hash='';
});
