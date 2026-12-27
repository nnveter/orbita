# Media analysis

[Русская версия](README.ru.md)

A demo plugin for Orbita. Each tool shows one type of plugin. The names of the tools and pages are in Russian.

| Tool | What it shows | Needed on the device |
|---|---|---|
| Кадр из видео (a frame of a video) | A wrapper over a command line program | FFmpeg, Python 3.9+ |
| Таблица Excel из CSV (an Excel table from CSV) | A Python library with pinned dependencies | Python 3.9+, access to PyPI at the first run |
| Распределённый анализ яркости (distributed brightness analysis) | split → parts → reduce, repeating single parts | FFmpeg, FFprobe, Python 3.9+ |
| Анализ битрейта (bitrate analysis), the page «Битрейт видео» | An interactive page with the UI SDK | FFprobe, Python 3.9+ |
| Квадраты чисел (squares of numbers) | A WebAssembly module without access to the device | — |

Tested on Windows and Linux on x86-64. All tools except WebAssembly run without a container; therefore, the device must be marked as trusted.

The plugin has no media files of others. FFmpeg is not in the package: it is installed on the device separately under its own licence.
