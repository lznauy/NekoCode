import unittest

from scripts.review_delivery import comparison


class ReviewDeliveryTest(unittest.TestCase):
    def test_only_compare_one_complete_report(self):
        task = {"review_complete": True, "review": {"summary": "answer"}}
        for tasks in ([], [task, task], [dict(task, review_complete=False)], [{}]):
            self.assertIsNone(comparison(tasks, "answer"))
        self.assertIsNone(comparison([task], ""))
        self.assertEqual(comparison([task], "answer\n"), "same_text")

    def test_formatting_is_distinct_from_a_changed_value(self):
        task = {"review_complete": True, "review": {"summary": '{"a":false,"b":[1,2]}'}}
        self.assertEqual(comparison([task], '{"b": [1, 2], "a":false}'), "same_json")
        for answer in ('{"a":0,"b":[1,2]}', '{"a":false,"b":[2,1]}', 'summary'):
            self.assertEqual(comparison([task], answer), "different")

    def test_compare_body_separately_from_summary(self):
        task = {"review_complete": True, "review": {"summary": "short", "accompanying_text": "full"}}
        self.assertEqual(comparison([task], "full"), "different")
        self.assertEqual(comparison([task], "full", "accompanying_text"), "same_text")
        self.assertIsNone(comparison([dict(task, review_complete=False)], "full", "accompanying_text"))
