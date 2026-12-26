import csv
import glob
import json
import os

from openpyxl import Workbook
from openpyxl.styles import Font

from common import OUT, progress

source = glob.glob(os.path.join(glob.escape(os.environ["CLUSTER_FILES"]), "*"))[0]
with open(source, encoding="utf-8-sig", newline="") as f:
    chosen = {"tab": "\t"}.get(os.environ["PARAM_DELIMITER"], os.environ["PARAM_DELIMITER"])
    if chosen == "auto":
        chosen = csv.Sniffer().sniff(f.read(8192), ",;\t").delimiter
        f.seek(0)
    rows = list(csv.reader(f, delimiter=chosen))
if len(rows) < 2:
    raise SystemExit("В таблице нет строк")


def number(text):
    try:
        return float(text.replace(",", "."))
    except ValueError:
        return None


head, body = rows[0], rows[1:]
book = Workbook()
sheet = book.active
sheet.title = "Данные"
sheet.append(head)
for i, row in enumerate(body):
    # Текст, похожий на формулу, остаётся текстом.
    values = [number(x) if number(x) is not None else ("'" + x if x[:1] in "=+-@" else x) for x in row]
    sheet.append(values)
    if i % 5000 == 0:
        progress(i / len(body), "Запись строк")
summary = {}
for k, name in enumerate(head):
    column = [number(r[k]) for r in body if k < len(r)]
    if column and None not in column:
        summary[name] = {"min": min(column), "max": max(column), "sum": sum(column), "mean": sum(column) / len(column)}
totals = book.create_sheet("Сводка")
totals.append(["Столбец", "Минимум", "Максимум", "Сумма", "Среднее"])
for name, x in summary.items():
    totals.append([name, x["min"], x["max"], x["sum"], x["mean"]])
for page in (sheet, totals):
    page.freeze_panes = "A2"
    for cell in page[1]:
        cell.font = Font(bold=True)
book.save(os.path.join(OUT, os.path.splitext(os.path.basename(source))[0] + ".xlsx"))
print(json.dumps({"rows": len(body), "summary": summary}, ensure_ascii=False))
