import sys
from PIL import Image, ImageDraw, ImageFont
SH, OUT, ICON = sys.argv[1], sys.argv[2], sys.argv[3]
INK=(10,9,8); PANEL=(18,16,14); BORDER=(38,34,30); BONE=(243,239,230); MUTED=(154,145,134); RED=(192,80,58)
F="/usr/share/fonts/opentype/inter/"
def font(w, s):
    for n in (f"InterDisplay-{w}.otf", f"Inter-{w}.otf"):
        try: return ImageFont.truetype(F+n, s)
        except OSError: pass
    raise SystemExit("no font "+w)
H1=font("SemiBold",54); P=font("Regular",26); TAG=font("Medium",20)

def wrap(d, text, f, width):
    out, line = [], ""
    for w in text.split():
        t = (line+" "+w).strip()
        if d.textlength(t, font=f) <= width: line = t
        else: out.append(line); line = w
    out.append(line); return out

def shot(src, title, body, name, crop_h=None):
    W,H=1280,800
    im=Image.new("RGB",(W,H),INK); d=ImageDraw.Draw(im)
    d.rectangle([0,0,W,6],fill=RED)
    x=88; y=200
    d.text((x,y-56),"AETHER PAY",font=TAG,fill=RED)
    for l in wrap(d,title,H1,560): d.text((x,y),l,font=H1,fill=BONE); y+=66
    y+=18
    for l in wrap(d,body,P,540): d.text((x,y),l,font=P,fill=MUTED); y+=38
    s=Image.open(SH+"/"+src).convert("RGB")
    if crop_h: s=s.crop((0,0,s.width,crop_h))
    th=640; tw=round(s.width*th/s.height)
    if tw>460: tw=460; th=round(s.height*tw/s.width)
    s=s.resize((tw,th),Image.LANCZOS)
    px=W-88-tw; py=(H-th)//2
    d.rounded_rectangle([px-2,py-2,px+tw+1,py+th+1],radius=18,outline=BORDER,width=2,fill=PANEL)
    mask=Image.new("L",(tw,th),0); ImageDraw.Draw(mask).rounded_rectangle([0,0,tw-1,th-1],radius=16,fill=255)
    im.paste(s,(px,py),mask)
    im.save(OUT+"/"+name,optimize=True)

shot("popup-home.png","Your Aether accounts, in your browser",
     "See your AETH balance and what you've paid, send and receive, all on aether-1.","screenshot-1-wallet.png")
shot("approve-x402.png","Every payment asks you first",
     "When a site asks to be paid, Aether Pay opens its own window: who's asking, how much, to whom, and the fee. Nothing is sent until you approve.","screenshot-2-approve.png", crop_h=1100)
shot("approve-connect.png","Sites see you only when you connect",
     "A website gets your address only after you connect it, and you choose which account.","screenshot-3-connect.png", crop_h=640)
shot("popup-receive.png","Post-quantum keys that stay with you",
     "Aether accounts sign with ML-DSA-44. Your recovery words are encrypted with your password and never leave this browser.","screenshot-4-receive.png")

# small promo tile 440x280
im=Image.new("RGB",(440,280),INK); d=ImageDraw.Draw(im)
d.rectangle([0,0,440,5],fill=RED)
ic=Image.open(ICON).convert("RGBA").resize((96,96),Image.LANCZOS); im.paste(ic,(40,92),ic)
d.text((160,96),"Aether Pay",font=font("SemiBold",40),fill=BONE)
for i,l in enumerate(["The Aether wallet","for your browser"]): d.text((162,148+i*28),l,font=font("Regular",22),fill=MUTED)
im.save(OUT+"/promo-small.png",optimize=True)
# 128 icon
Image.open(ICON).convert("RGBA").resize((128,128),Image.LANCZOS).save(OUT+"/icon-128.png",optimize=True)
