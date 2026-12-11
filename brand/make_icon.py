from pathlib import Path
from PIL import Image, ImageDraw

# Draw at 4x for antialiased edges at desktop icon sizes.
s = 4
art = Image.new("RGBA", (256*s,256*s))
d = ImageDraw.Draw(art)
def rounded(box, radius, color):
    d.rounded_rectangle(tuple(int(p*s) for p in box), radius*s, fill=color)
def line(points, color, width):
    d.line([(x*s,y*s) for x,y in points], fill=color, width=width*s, joint="curve")
rounded((5,5,251,251),57,"#23604C")
rounded((68,66,188,79),6,"#F5D38A")
rounded((77,80,179,95),7,"#F8F6ED")
rounded((63,91,193,201),23,"#F8F6ED")
rounded((73,111,183,182),15,"#D8E9CA")
d.ellipse((100*s,113*s,158*s,171*s),fill="#357159")
line([(129,123),(129,142),(141,149)],"#FFFFFF",5)
art.resize((256,256),Image.Resampling.LANCZOS).save(Path(__file__).with_name("icon.png"))
