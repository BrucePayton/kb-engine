#!/usr/bin/env python3
"""Loopback-only synthetic Feishu wiki for isolated KB-Engine acceptance."""
import argparse, json, os, re
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit, parse_qs
from threading import Lock

counts, lock = Counter(), Lock()
class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args): pass
    def reply(self, obj, code=200):
        body=json.dumps(obj).encode(); self.send_response(code); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_POST(self):
        body=json.loads(self.rfile.read(int(self.headers.get('Content-Length',0))) or b'{}')
        if self.path!='/open-apis/auth/v3/tenant_access_token/internal' or body!={'app_id':'m4-fixture','app_secret':'m4-fixture-only'}: return self.reply({'code':1},403)
        self.reply({'code':0,'tenant_access_token':'m4-test-token','expire':7200})
    def do_GET(self):
        u=urlsplit(self.path); q=parse_qs(u.query)
        if u.path=='/stats':
            with lock: stats=dict(counts)
            return self.reply(stats)
        if self.headers.get('Authorization')!='Bearer m4-test-token': return self.reply({'code':1},403)
        if u.path=='/open-apis/wiki/v2/spaces': data={'items':[{'space_id':'space1','name':'M4 Synthetic'}],'has_more':False}
        elif u.path=='/open-apis/wiki/v2/spaces/space1/nodes':
            pos=int(q.get('page_token',['0'])[0]); size=min(50,int(q.get('page_size',['50'])[0])); end=min(640,pos+size)
            with lock:
                counts['page:'+str(pos)]+=1
                fail=pos==100 and os.getenv('M4_FAIL_PAGE_ONCE')=='1' and counts['page:100']==1
            if fail: return self.reply({'code':400,'msg':'injected synthetic listing interruption'},400)
            data={'items':[dict(space_id='space1',node_token=f'node{i:04}',obj_token=f'obj{i:04}',obj_type='docx',node_type='origin',title=f'Synthetic document {i}',obj_edit_time='1700000000') for i in range(pos,end)],'has_more':end<640,'page_token':str(end) if end<640 else ''}
        elif (m:=re.fullmatch('/open-apis/docx/v1/documents/(obj[0-9]{4})/blocks',u.path)):
            doc=m[1]; text=doc+'-body';
            with lock: counts['body:'+doc]+=1
            data={'items':[{'block_id':doc,'block_type':1,'children':[text],'page':{}},{'block_id':text,'parent_id':doc,'block_type':2,'text':{'elements':[{'text_run':{'content':'Synthetic content '+doc}}]}}],'has_more':False}
        else:
            with lock: counts['unknown:'+u.path]+=1
            return self.reply({'code':404,'msg':'unknown fixture route'},404)
        self.reply({'code':0,'msg':'ok','data':data})
if __name__=='__main__':
    p=argparse.ArgumentParser(); p.add_argument('--port',type=int,default=0); args=p.parse_args(); s=ThreadingHTTPServer(('127.0.0.1',args.port),Handler); print('http://127.0.0.1:'+str(s.server_port),flush=True); s.serve_forever()
