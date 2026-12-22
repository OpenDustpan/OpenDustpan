import json,os,subprocess,re,sys
W='/home/user/wt/passkey-challenge/'; D='/tmp/claude-0/s/555654994712/scratchpad/pc-mut2/'
os.makedirs(D,exist_ok=True)
H='internal/api/server/passkeysignin.go'; V='internal/mfasvc/service.go'; B='internal/mfasvc/breakglass.go'; R='internal/signinsvc/refuse.go'; A='pkg/dustpan/area_mfa.go'
API=('./internal/api/server','PasskeySignIn'); M=('./internal/mfasvc','ClientThat'); SG=('./internal/signinsvc','ClientThat'); DP=('./pkg/dustpan','NewPasskeyService')
D1='context.WithTimeout(context.WithoutCancel(r.Context()), refusalAppendTimeout)'
D2='context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)'
nil_=' || h.signIn.challengeSealer == nil'
def at(s,anchor,old,new):
    i=s.index(anchor); j=s.index(old,i); return s[:j]+new+s[j+len(old):]
ms=[
('handler refusal keeps the request context',H,lambda s:at(s,'func (h *Handler) refusePasskeySignIn',D1,'context.WithTimeout(r.Context(), refusalAppendTimeout)'),API),
('handler opens the cookie with the request context',H,lambda s:at(s,'func (h *Handler) openChallenge',D1,'context.WithTimeout(r.Context(), refusalAppendTimeout)'),API),
('service refusal keeps the context',V,lambda s:at(s,'func (s *Service) refuse(',D2,'context.WithTimeout(ctx, denyTimeout)'),M),
('service FinishSignIn keeps the context',V,lambda s:at(s,'func (s *Service) FinishSignIn(','context.WithoutCancel(ctx)','ctx'),M),
('noteFailure keeps the context',B,lambda s:at(s,'func (s *Service) noteFailure',D2,'context.WithTimeout(ctx, denyTimeout)'),M),
('sign-in service refusal keeps the context',R,lambda s:at(s,'func (s *Service) record',D2,'context.WithTimeout(ctx, denyTimeout)'),SG),
('begin budget refusal not recorded',H,lambda s:at(s,'h.admitPasskeyStart(ctx); err != nil','h.refuseOverBudget(w, r, err)','h.writeError(ctx, w, err)'),API),
('finish budget refusal not recorded',H,lambda s:at(s,'h.admitPasskeyFinish(ctx); err != nil {\n		h.','h.refuseOverBudget(w, r, err)','h.writeError(ctx, w, err)'),API),
('budget entry not by address',H,lambda s:at(s,'Code: overBudgetCode','ByClient: true','ByClient: false'),API),
('budget entry shares the key of another site',H,lambda s:at(s,'denials.KeyHint{Code: ','overBudgetCode','signInWebauthnAuditActor'),API),
('begin without the sealer check',H,lambda s:at(s,'func (h *Handler) beginPasskeySignIn',nil_,''),API),
('finish without the sealer check',H,lambda s:at(s,'func (h *Handler) finishPasskeySignIn',nil_,''),API),
('wiring without the ticket store check',A,lambda s:at(s,'used, ok := store.(session.TicketStore)','if !ok {','if false && !ok {'),DP),
]
for n,f,fn,(pkg,run) in ms:
    if sys.argv[1:] and not any(a in n for a in sys.argv[1:]): continue
    s=open(W+f).read(); t=fn(s); assert t!=s,n
    open(D+'m.go','w').write(t); json.dump({'Replace':{W+f:D+'m.go'}},open(D+'o.json','w'))
    r=subprocess.run(['go','test','-overlay',D+'o.json','-count=1','-run',run,pkg],cwd=W,capture_output=True,text=True)
    o=r.stdout+r.stderr; fails=re.findall(r'--- FAIL: (\S+)',o)
    print('NO RESULT (disk)' if 'no space' in o else 'SURVIVED' if r.returncode==0 else 'killed' if fails else 'BUILD/OTHER','|',n,'|',', '.join(dict.fromkeys(fails)) if fails else o[-300:] if r.returncode else '',flush=True)
