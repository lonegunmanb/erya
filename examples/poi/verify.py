import csv,random,unittest
from schema import *
from engine import read,replay
def sample(n):
    return read(next((ROOT/'data').glob('%02d_*.csv'%n)))
def times(tr,key):
    return [d['known'] for d in tr if d[key]]
def items(tr):
    return [(s['known'],w['anchors']) for s in tr for w in s['wake']]
class Lab(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.ts={i:replay(sample(i))[0] for i in range(1,21)}
    def test_all_scenarios(self):
        wakes={1:[304],3:[304,307],4:[25],9:[299],13:[304],19:[304],20:[304]}
        for i,t in self.ts.items():
            self.assertEqual(times(t,'wake'),wakes.get(i,[]),i)
        self.assertEqual(times(self.ts[1],'opened'),[299,304])
        self.assertEqual(times(self.ts[2],'held'),[304,305])
        self.assertEqual(times(self.ts[3],'contested'),[306])
        self.assertEqual(times(self.ts[3],'cleared'),[306,308])
        self.assertEqual(times(self.ts[4],'opened'),[14,25])
        for i in (5,6): self.assertEqual(times(self.ts[i],'opened'),[25])
        self.assertEqual(times(self.ts[7],'opened'),[25])
        self.assertEqual(times(self.ts[7],'closed'),[30])
        self.assertEqual(times(self.ts[11],'opened'),[299])
        self.assertEqual(times(self.ts[16],'opened'),[299])
        self.assertEqual(times(self.ts[17],'hints'),[20])
        for i in (8,12,15,18): self.assertFalse(times(self.ts[i],'leads') or times(self.ts[i],'hints'))
        self.assertEqual(items(self.ts[9]),[(299,('n:a','n:dev'))])
        self.assertEqual(items(self.ts[20]),[(304,('n:p21',)),(304,('n:p67',))])
        self.assertEqual(self.ts[19][-2]['active'][0]['focal_roots'][0],['bk'])
    def test_type_blind(self):
        self.assertEqual(items(self.ts[1]),items(self.ts[13]))
        self.assertEqual(self.ts[13][-2]['wake'][0]['people'],[])
        self.assertEqual(self.ts[1][-2]['wake'][0]['people'],['n:a'])
    def test_renaming(self):
        rng=random.Random(17)
        for n in range(1,21):
            for _ in range(5):
                mapping=dict(zip(ROLES,rng.sample(ROLES,len(ROLES))))
                rows=sample(n)
                def rename(v):
                    return 'n:q'+v[2:] if v.startswith('n:') else mapping.get(v,v)
                for d in rows:
                    if 'fact' in d:
                        p,a=d['fact']; d['fact']=(p,tuple(map(rename,a)))
                tr,_=replay(rows)
                self.assertEqual(items(tr),[(k,tuple(map(rename,a))) for k,a in items(self.ts[n])])
                for v,w in zip(tr,self.ts[n]):
                    self.assertEqual(v['leads'],sorted(tuple(map(rename,a)) for a in w['leads']))
                    self.assertEqual(v['hints'],sorted(tuple(map(rename,a)) for a in w['hints']))
    def test_prefix(self):
        for n in range(1,21):
            rows=sample(n)
            for i,d in enumerate(self.ts[n]):
                tr,_=replay([v for v in rows if v['k']<=d['known']])
                self.assertEqual(tr,self.ts[n][:i+1])
    def test_batch_order(self):
        for n in range(1,21):
            rows=sorted(reversed(sample(n)),key=lambda d:d['k'])
            self.assertEqual(replay(rows)[0],self.ts[n])
    def test_no_domain_literals(self):
        for l in RULES:
            self.assertTrue(all('"'+v+'"' not in l for v in ROLES+KINDS))
    def test_mute_one_message(self):
        for i in ('m0','m1','m2','fresh','u','pc'):
            tr,_=replay([d for d in sample(1) if d['id']!=i])
            self.assertFalse(items(tr))
if __name__=='__main__': unittest.main(verbosity=2)
