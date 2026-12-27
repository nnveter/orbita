package org.orbita.agent;

import java.util.HashMap;
import java.util.Locale;
import java.util.Map;

/**
 * Texts in the language of the phone. The Russian text in the code is the key
 * of a translation; android/main.go puts those of lang/*.json into Words.
 */
final class Texts {
    private static final Map<String, String> words = new HashMap<>();
    private static String loaded = "";

    /** The language of the phone if there is one, else English. */
    static String lang() {
        String l = Locale.getDefault().getLanguage();
        return l.equals("ru") || Words.of(l) != null ? l : "en";
    }

    static synchronized String t(String text) {
        String l = lang();
        if (!l.equals(loaded)) {
            words.clear();
            String[] list = Words.of(l);
            for (int i = 0; list != null && i + 1 < list.length; i += 2) words.put(list[i], list[i + 1]);
            loaded = l;
        }
        return words.getOrDefault(text, text);
    }
}
