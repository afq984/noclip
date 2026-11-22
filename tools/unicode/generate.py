# Run from the repository root with Python 3.14 (Unicode 16.0.0), then gofmt
# internal/coordapi/unicode_tables.go and internal/screen/width.go.
# Only canonical data is needed: Hangul is handled algorithmically in Go.
import unicodedata as u
from pathlib import Path
p=Path('internal/coordapi/unicode_tables.go')
d={};c={};cl={}
for n in range(0x110000):
 ch=chr(n); dec=u.decomposition(ch)
 if dec and not dec.startswith('<') and not 0xac00 <= n < 0xd7a4:
  a=[int(x,16) for x in dec.split()];d[n]=a
  if len(a)==2 and u.normalize('NFC',''.join(map(chr,a)))==ch:c[tuple(a)]=n
 if u.combining(ch):cl[n]=u.combining(ch)
with p.open('w') as f:
 f.write('// Code generated from Python unicodedata '+u.unidata_version+' canonical data (Unicode-3.0); DO NOT EDIT.\n// See THIRD_PARTY_LICENSES.\npackage coordapi\n')
 f.write('var decompositions = map[rune][]rune{\n')
 for k,v in d.items():f.write(f'0x{k:x}: {{'+','.join(f'0x{x:x}' for x in v)+'},\n')
 f.write('}\nvar compositions = map[[2]rune]rune{\n')
 for k,v in c.items():f.write('{'+','.join(f'0x{x:x}' for x in k)+f'}}:0x{v:x},\n')
 f.write('}\nvar combiningClass = map[rune]int{\n')
 for k,v in cl.items():f.write(f'0x{k:x}:{v},\n')
 f.write('}\n')
ranges=[];start=None;end=None
for n in range(0x110000):
 if u.category(chr(n))!='Cn' and u.east_asian_width(chr(n)) in ('W','F'):
  if end is not None and n==end+1:end=n
  else:
   if start is not None:ranges.append((start,end))
   start=end=n
if start is not None:ranges.append((start,end))
with Path('internal/screen/width.go').open('w') as f:
 f.write('// Code generated from Unicode '+u.unidata_version+' East Asian Width data (Unicode-3.0); DO NOT EDIT.\n// See THIRD_PARTY_LICENSES.\npackage screen\nimport "unicode"\nvar wide = [][2]rune{\n')
 for a,b in ranges:f.write(f'{{0x{a:x},0x{b:x}}},\n')
 f.write('}\nfunc Width(r rune) int { if r < 32 || r == 127 || unicode.Is(unicode.Mn,r) || unicode.Is(unicode.Me,r) || unicode.Is(unicode.Cf,r) { return 0 }; lo,hi:=0,len(wide);for lo<hi {m:=(lo+hi)/2;if wide[m][1]<r {lo=m+1}else{hi=m}};if lo<len(wide)&&wide[lo][0]<=r{return 2};return 1 }\n')
