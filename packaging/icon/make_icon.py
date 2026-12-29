#!/usr/bin/env python3
"""Regenerate the .ico files from pingping-512.png, the master logo.

The master is the oscilloscope tile with the cyan double-spike trace. The
tray alert variant is the same tile with a red badge, so the two tray states
differ by more than colour alone at 16px.

Run: python3 make_icon.py
"""
from PIL import Image, ImageDraw

master = Image.open("pingping-512.png").convert("RGBA")

master.save("pingping.ico",
            sizes=[(256, 256), (128, 128), (64, 64), (48, 48),
                   (32, 32), (24, 24), (16, 16)])
master.save("tray-ok.ico", sizes=[(32, 32), (24, 24), (20, 20), (16, 16)])

alert = master.copy()
d = ImageDraw.Draw(alert)
s = alert.width
d.ellipse([s * 0.62, s * 0.62, s * 0.97, s * 0.97],
          fill=(255, 60, 50, 255), outline=(255, 255, 255, 255), width=18)
alert.save("tray-alert.ico", sizes=[(32, 32), (24, 24), (20, 20), (16, 16)])

print("wrote pingping.ico, tray-ok.ico, tray-alert.ico")
