"""Deterministic synthetic controls. Does not inspect the rule text."""
from schema import ROOT
import csv
header='id known at end source op x r y ref'.split()
def row(i,k,src,op,x='',r='',y='',a='',b='',ref=''):
    return [i,k,a,b,src,op,'n:'+x if x else '',r,('n:'+y if y and op!='kind' else y),ref]
def save(name,rows):
    with (ROOT/'data'/(name+'.csv')).open('w',encoding='utf8',newline='') as f:
        w=csv.writer(f,lineterminator='\n'); w.writerow(header); w.writerows(sorted(rows,key=lambda x:x[1]))
def hist(x,r,y,prefix):
    return [row(prefix+str(j),j*60+10,'history','edge',x,r,y) for j in range(4)]+[row(prefix+'c',298,'archive','coverage',r=r,a=0,b=298)]
def contact(t=304,source='feed_b'):
    return [row('u',t,'archive','coverage',r='contacts',a=0,b=t),
            *[row('m'+str(j),t,source,'edge','v'+str(j),'contacts','a') for j in range(3)]]
a=hist('a','uses','b','p')+[row('type',0,'registry','kind','a',y='person'),
    row('fresh',299,'feed_a','edge','a','uses','c'),row('later',364,'clock','tick')]
save('01_shift',a+contact())
save('02_same_feed',a+contact(source='feed_a')+[row('rp',305,'paper','copy',ref='fresh')])
save('03_repair',a+contact()+[row('rp',305,'paper','copy',ref='fresh'),row('rt',306,'audit','refute',ref='fresh'),
    row('rv',307,'audit','withdraw',ref='rt'),row('rw',308,'audit','withdraw',ref='fresh')])
b=[row('f',0,'schema','functional',r='state'),row('d',0,'registry','different','red',y='blue'),
   row('a',12,'probe_a','edge','valve','state','red',10,12),
   row('b',14,'probe_b','edge','valve','state','blue',11,14),
   row('c',15,'spec','forbidden','valve','sends','line',15,50),
   row('z',25,'meter','edge','valve','sends','line'),row('t',90,'clock','tick')]
save('04_machine',b)
save('05_disjoint',[v if v[0]!='b' else row('b',14,'probe_b','edge','valve','state','blue',13,14) for v in b])
save('06_unresolved',[v for v in b if v[0]!='d'])
c=[row('expect',0,'plan','expected','bus','at','stop',15,18),row('t',23,'clock','tick'),
   row('cov',25,'reader','coverage',r='at',a=15,b=23),row('late',30,'log','edge','bus','at','stop',17)]
save('07_late',c)
save('08_no_coverage',[v for v in c if v[0]!='cov'])
d=hist('a','controls','dev','b')+hist('a','uses','tool','h')+[
    row('type',0,'directory','kind','a',y='person'),row('new',290,'reader','edge','a','uses','tool2'),
    row('f',291,'contract','forbidden','dev','sends','node',291,310),
    row('g',299,'meter','edge','dev','sends','node')]
save('09_bridge',d)
save('10_hub',d+[row('extra',10,'past','edge','other','controls','dev')])
save('11_silence',hist('pump','sends','reader','k')+[row('t',298,'clock','tick'),row('cv',299,'meter','coverage',r='sends',a=240,b=299)])
save('12_cold',[row('x',1,'s1','edge','a','uses','b'),row('y',10,'s2','edge','a','uses','c')]+contact(30)[1:])
save('13_mirror',[row('t',0,'registry','kind','a',y='system')]+[v for v in a if v[0]!='type']+contact())
save('14_unrelated',a+[row('t2',0,'registry','kind','other',y='person')]+
    [v[:8]+['n:other']+v[9:] if v[4]=='feed_b' else v for v in contact()])
save('15_stable',hist('a','uses','b','p')+[row('u',299,'feed','edge','a','uses','b')])
save('16_broadcast',[row('c',299,'archive','coverage',r='sends',a=0,b=239)]+
     [row('o'+str(j),299,'s','edge','a','sends','v'+str(j)) for j in range(4)])
co=[row('a1',5,'device','edge','a','accesses','u'),row('b1',12,'device','edge','b','accesses','u'),
    row('a2',19,'sensor','edge','a','at','site'),row('b2',20,'sensor','edge','b','at','site')]
save('17_sparse',co)
save('18_public',co+[row('p'+str(i),15,'sensor','edge','c'+str(i),'at','site') for i in range(3)])
save('19_confirmed',a+contact()+[row('bk',305,'feed_c','confirm',ref='fresh'),row('rm',306,'audit','withdraw',ref='fresh')])
# Independent clusters in one stream, including common hubs and a legal coordinated change.
mix=[]
for j in range(80):
    for i in range(4):
        mix.append(row(f'h{j}_{i}',10+i*60,'reader','edge','p'+str(j),'uses','w'+str(j)))
    mix.extend([row(f'k{j}',0,'registry','kind',f'p{j}',y='person'),
                row(f'l{j}',293,'public','edge',f'p{j}','at','hub'),
                row(f'n{j}',299,'reader','edge',f'p{j}','uses',f'w{j}' if j not in (21,67,40) else f'new{j}')])
for role in ['contacts','uses']: mix.append(row('cov'+role,298,'archive','coverage',r=role,a=0,b=298))
for j in (21,67,8):
    for k in range(3): mix.append(row(f'm{j}_{k}',304,'bus','edge',f'v{j}_{k}','contacts',f'p{j}'))
save('20_mixed',mix)
