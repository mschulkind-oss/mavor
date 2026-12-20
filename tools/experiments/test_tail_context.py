"""Tests for research-only tail-context comparisons, not the production merger."""
import io
import struct
import unittest
import wave

from tail_context import (RATE, attenuate, cut, lexical_merge, midpoint_merge,
                          response_words, wav_bytes, word_error_rate)


class MergeTests(unittest.TestCase):
    def test_lexical_overlap(self):
        self.assertEqual(lexical_merge("keep these words", "these words and more"),
                         "keep these words and more")

    def test_lexical_match_can_erase_real_repetition(self):
        # Identical text is compatible with overlap OR with a new spoken repeat.
        # Without audio positions the two situations cannot be distinguished.
        self.assertEqual(lexical_merge("say go go", "go go now"), "say go go now")
        self.assertNotEqual(lexical_merge("say go go", "go go now"),
                            "say go go go go now")

    def test_recognition_disagreement_defeats_text_alignment(self):
        self.assertEqual(lexical_merge("inspect the source code",
                                       "the source coat then continue"),
                         "inspect the source code the source coat then continue")

    def test_timestamp_ownership_keeps_repeated_words(self):
        left = [{"word": "go", "start": 0, "end": 1},
                {"word": "go", "start": 1, "end": 2}]
        right = [{"word": "go", "start": 0, "end": 1},
                 {"word": "go", "start": 1, "end": 2},
                 {"word": "now", "start": 2, "end": 3}]
        self.assertEqual(midpoint_merge(left, right, 1, 1.5), "go go go now")

    def test_timestamp_drift_can_lose_boundary_word(self):
        # Same physical word falls on opposite sides in the two alignments.
        left = [{"word": "ending", "start": 1.6, "end": 1.8}]
        right = [{"word": "ending", "start": 1.2, "end": 1.4}]
        self.assertEqual(midpoint_merge(left, right, 0, 1.5), "")

    def test_timestamp_drift_can_duplicate_boundary_word(self):
        left = [{"word": "ending", "start": 1.2, "end": 1.4}]
        right = [{"word": "ending", "start": 1.6, "end": 1.8}]
        self.assertEqual(midpoint_merge(left, right, 0, 1.5), "ending ending")

    def test_missing_timestamps_refused(self):
        with self.assertRaises(ValueError):
            midpoint_merge([], [], 0, 1)

    def test_segment_times_are_not_word_times(self):
        native = {"response": {"segments": [{"t0": 0, "t1": 20000,
                                              "tokens": [{"text": "hello", "confidence": 0.9}]}]}}
        self.assertEqual(response_words(native), [])

    def test_nested_word_times_are_available(self):
        words = [{"word": "hello", "start": 0, "end": 1}]
        self.assertEqual(response_words({"response": {"segments": [{"words": words}]}}), words)

    def test_cut_partitions_samples_exactly(self):
        pcm = struct.pack("<4h", 100, 200, 300, 400)
        self.assertEqual(cut(pcm, 0, 2 / RATE) + cut(pcm, 2 / RATE), pcm)

    def test_attenuation_changes_gain_not_coverage(self):
        pcm = struct.pack("<3h", -1000, 0, 1000)
        self.assertEqual(attenuate(pcm, 0.02), struct.pack("<3h", -20, 0, 20))

    def test_wav_round_trip(self):
        pcm = struct.pack("<3h", -1000, 0, 1000)
        with wave.open(io.BytesIO(wav_bytes(pcm))) as w:
            self.assertEqual((w.getnchannels(), w.getsampwidth(), w.getframerate()),
                             (1, 2, RATE))
            self.assertEqual(w.readframes(w.getnframes()), pcm)

    def test_word_error_rate_counts_repetition(self):
        self.assertEqual(word_error_rate("go go now", "go now"), 1 / 3)
        self.assertEqual(word_error_rate("Go, now!", "go now"), 0)


if __name__ == "__main__":
    unittest.main()
